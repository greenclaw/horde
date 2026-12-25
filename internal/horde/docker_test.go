package horde

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

const dkIdle, dkTwo = "sha256:idle", "sha256:two" // image ids

// dockerFake is a repository whose profile has value under Docker (no key when ""), the working directory in it, and a
// fake docker on PATH: it logs every call to calls, answers the reads from files and fails the call that starts with the
// text before "|" in fail. With "killed" there
// docker dies without a word. volumes.<id> and containers.<id>, when a test writes them, hold from the removal of that
// container on. images.2, when a test writes it, answers every image listing after the first.
func dockerFake(t *testing.T, value string) (fake, main string) {
	t.Helper()
	text := "# p\n"
	if value != "" {
		text += "Docker: " + value + "\n"
	}
	main, _ = profileSetRepo(t, text)
	fake = t.TempDir()
	container := func(id, name, image, ref string, running bool, volume, network, networkID string) map[string]any {
		status := "exited"
		if running {
			status = "running"
		}
		return map[string]any{"Id": id, "Name": "/" + name, "Image": image, "Created": time.Now().Add(-50 * time.Hour).Format(time.RFC3339Nano),
			"State":  map[string]any{"Status": status, "Running": running},
			"Mounts": []any{map[string]string{"Type": "bind", "Source": "/x"}, map[string]string{"Type": "volume", "Name": volume}},
			// docker empties NetworkID for a container that never started and keeps the name (probed 2026-12-22)
			"NetworkSettings": map[string]any{"Networks": map[string]any{network: map[string]string{"NetworkID": networkID}}},
			// every container has the project's compose label, the foreign ones too: a base image hands it down
			"Config": map[string]any{"Image": ref, "Labels": map[string]string{"com.docker.compose.project": "shop"}}}
	}
	cs, err := json.Marshal([]any{
		container("c0web", "shop-web-1", "sha256:app", "shop-web:dev", true, "shop-task-1_db", "shop-task-1_default", "n0used"),
		container("c0old", "shop-old", "sha256:gone", "sha256:gone", false, "shop-task-1_held", "shop-task-1_held", ""),
		container("c0alien", "secret-db", "sha256:alien", "secret:1", true, "secret_data", "bridge", "n0bridge"),
		container("c0like", "myshop-web", "sha256:held", "shop-held:1", false, "0123abcd", "old-name", "n0renamed"),
	})
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(fake, "ids"), "c0web\nc0old\nc0alien\nc0like\n")
	testkit.Write(t, filepath.Join(fake, "containers"), string(cs))
	testkit.Write(t, filepath.Join(fake, "images"), dockerImages(
		"sha256:app shop-web dev", dkTwo+" shop-api 1", dkTwo+" secret-api 1", dkIdle+" shop-idle 2", "sha256:held shop-held 1",
		"sha256:alien secret 1", "sha256:like myshop-web 1", "sha256:org shop-org/tool 1", "sha256:none <none> <none>", "sha256:dig shop-dig <none>"))
	testkit.Write(t, filepath.Join(fake, "volumes"), dockerNames("- shop-task-1_db", "- shop-task-1_held", "- shop-task-1_free", "- shop-wide", "- secret_data", "- 0123abcd", "- shop-task-twin"))
	testkit.Write(t, filepath.Join(fake, "networks"), dockerNames("n0used shop-task-1_default", "n0held shop-task-1_held", "n0free shop-task-1_net", "n0end shop-task-1_end",
		"n0renamed shop-task-1_renamed", "n0wide shop-lan", "n0bridge bridge", "n0host host", "n0none none", "n0secret secret_default", "n0twin shop-task-twin", "n0d1 shop-task-dup", "n0d2 shop-task-dup"))
	bin := t.TempDir()
	testkit.Executable(t, filepath.Join(bin, "docker"), `#!/bin/sh
cd "$FAKE_DOCKER" || exit 9
echo "$*" >> calls
if [ "$1 $2" = 'container rm' ]; then for f in volumes containers; do if [ -f "$f.$4" ]; then mv "$f.$4" "$f"; fi; done; fi
if [ -f fail ]; then
  what=$(cut -d'|' -f1 fail)
  case "$*" in "$what"*) if grep -q '|killed$' fail; then kill -9 $$; fi; cut -d'|' -f2 fail >&2; echo second line >&2; exit 1;; esac
fi
case "$1 $2" in
'container ls') cat ids;;
'container inspect')
  if [ -f race ]; then rm race; echo '[]'; echo 'Error response from daemon: No such container: c0gone' >&2; exit 1; fi
  cat containers;;
'volume ls') cat volumes;;
'volume inspect')
  if [ -f recreated ] && [ -f seen ]; then echo '[{"CreatedAt":"2026-12-22T09:00:00Z"}]'; else touch seen; echo '[{"CreatedAt":"2026-12-01T09:00:00Z"}]'; fi;;
'network ls') cat networks;;
'network inspect') if [ "$3" = n0end ]; then echo '[{"Containers":{"ep-1":{"Name":"secret-lb"}}}]'; else echo '[{"Containers":{}}]'; fi
  if [ -f containers.2 ]; then mv containers.2 containers; fi;;
'image ls') if [ -f listed ] && [ -f images.2 ]; then cat images.2; else touch listed; cat images; fi;;
esac
`)
	t.Setenv("FAKE_DOCKER", fake)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(main)
	return fake, main
}

// dockerNames is what docker volume ls and docker network ls print with --format json for rows of "id name".
func dockerNames(rows ...string) string {
	var out strings.Builder
	for _, r := range rows {
		f := strings.Fields(r)
		b, _ := json.Marshal(map[string]string{"ID": f[0], "Name": f[1]})
		out.Write(append(b, '\n'))
	}
	return out.String()
}

// dockerImages is what docker image ls --format json prints for rows of "id repository tag".
func dockerImages(rows ...string) string {
	var out strings.Builder
	for _, r := range rows {
		f := strings.Fields(r)
		b, _ := json.Marshal(map[string]string{"ID": f[0], "Repository": f[1], "Tag": f[2], "Size": "12MB"})
		out.Write(append(b, '\n'))
	}
	return out.String()
}

func docker(args ...string) (int, string) {
	var out, errb bytes.Buffer
	code := run(append([]string{"docker"}, args...), &out, &errb)
	return code, out.String() + errb.String()
}

// dockerCalls are the fake's calls; changes only those that are no read.
func dockerCalls(t *testing.T, fake string) (all, changes []string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fake, "calls"))
	if os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		all = append(all, l)
		if f := strings.Fields(l); f[1] != "ls" && f[1] != "inspect" {
			changes = append(changes, l)
		}
		for _, w := range strings.Fields(strings.Replace(l, "container rm -v ", "container rm ", 1)) { // the one place for -v
			if slices.Contains([]string{"-f", "--force", "-v", "--volumes", "prune", "run", "exec", "build"}, w) {
				t.Errorf("docker called with %q", l)
			}
		}
	}
	return all, changes
}

// dockerEdit changes the containers the fake answers with: 0 shop-web-1, 1 shop-old, 2 secret-db, 3 myshop-web.
func dockerEdit(t *testing.T, fake string, change func(cs []map[string]any)) {
	t.Helper()
	file := filepath.Join(fake, "containers")
	var cs []map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, file)), &cs); err != nil {
		t.Fatal(err)
	}
	change(cs)
	data, err := json.Marshal(cs)
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, file, string(data))
}

// dockerVolumes are the mounts of a container with these volumes.
func dockerVolumes(names ...string) (out []any) {
	for _, n := range names {
		out = append(out, map[string]string{"Type": "volume", "Name": n})
	}
	return out
}

type dockerLogRow struct {
	Repo, Event, Verb, Result string
	Names                     []string
}

func dockerLogRows(t *testing.T) (rows []dockerLogRow) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl"))
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r dockerLogRow
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, r)
	}
	return rows
}

func TestDockerListShowsOnlyOwnNames(t *testing.T) {
	fake, _ := dockerFake(t, "clean-up shop-*")
	code, out := docker("list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, want := range []string{"shop-web-1", "running", "shop-web:dev", "2d", "shop-old", "exited", "shop-api:1", "shop-idle:2", "12MB",
		"others, not shown: 2 containers, 3 images, 2 untagged images, 7 volumes, 13 networks",
		"volumes and networks need"} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"secret", "myshop", "shop-org", "shop-dig", "shop-task", "shop-wide", "shop-lan"} {
		if strings.Contains(out, bad) {
			t.Errorf("list names %q:\n%s", bad, out)
		}
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "12MB") && strings.Contains(l, "not used by an own container") == strings.Contains(l, "shop-web:dev") {
			t.Errorf("use of the image: %q", l)
		}
	}
	if _, changes := dockerCalls(t, fake); len(changes) > 0 {
		t.Errorf("list changed something: %q", changes)
	}
	if rows := dockerLogRows(t); len(rows) > 0 {
		t.Errorf("list logged %+v", rows)
	}
}

func TestDockerStopAndRemoveOwn(t *testing.T) {
	fake, main := dockerFake(t, "clean-up `other-thing`, shop-*")
	testkit.Write(t, filepath.Join(fake, "race"), "") // a container gone between the listing and the inspect
	if code, out := docker("stop", "shop-web-1"); code != 0 || !strings.Contains(out, "stopped shop-web-1") {
		t.Fatalf("stop: exit %d: %s", code, out)
	}
	if code, out := docker("remove", "shop-old", "shop-idle:2", "shop-old"); code != 0 || !strings.Contains(out, "removed shop-old") || !strings.Contains(out, "removed shop-idle:2") {
		t.Fatalf("remove: exit %d: %s", code, out)
	}
	_, changes := dockerCalls(t, fake)
	if want := []string{"container stop c0web", "container rm -v c0old", "rmi --no-prune sha256:idle"}; !slices.Equal(changes, want) {
		t.Errorf("calls %q, want %q", changes, want)
	}
	rows := dockerLogRows(t)
	if len(rows) != 2 || rows[0].Repo != main || rows[0].Event != "docker" || rows[0].Verb != "stop" || !strings.HasPrefix(rows[0].Result, "done") ||
		rows[1].Verb != "remove" || !slices.Equal(rows[1].Names, []string{"shop-old", "shop-idle:2"}) {
		t.Errorf("log %+v", rows)
	}
}

// An image with a foreign name too loses only the own one, by name and only while that name is still the same image.
func TestDockerRemoveSharedImage(t *testing.T) {
	fake, _ := dockerFake(t, "clean-up shop-*")
	if code, out := docker("remove", "shop-api:1"); code != 0 || strings.Contains(out, "secret") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if _, changes := dockerCalls(t, fake); !slices.Equal(changes, []string{"rmi --no-prune shop-api:1"}) {
		t.Errorf("calls %q", changes)
	}
	fake, _ = dockerFake(t, "clean-up shop-*")
	testkit.Write(t, filepath.Join(fake, "images.2"), dockerImages("sha256:new shop-api 1", dkTwo+" secret-api 1"))
	if code, out := docker("remove", "shop-api:1"); code != 1 || !strings.Contains(out, "another image") {
		t.Errorf("name moved: exit %d: %s", code, out)
	}
	if _, changes := dockerCalls(t, fake); len(changes) > 0 {
		t.Errorf("name moved: calls %q", changes)
	}
}

func TestDockerRefusalsChangeNothing(t *testing.T) {
	const notOurs = "not this project's"
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"own and foreign container, the label matches", []string{"stop", "shop-web-1", "secret-db"}, notOurs},
		{"own and foreign image", []string{"remove", "shop-idle:2", "secret:1"}, notOurs},
		{"looks alike", []string{"remove", "shop-old", "myshop-web"}, notOurs},
		{"image looks alike", []string{"remove", "myshop-web:1"}, notOurs},
		{"a star stays inside one path part", []string{"remove", "shop-org/tool:1"}, notOurs},
		{"other name of an own image", []string{"remove", "secret-api:1"}, notOurs},
		{"foreign and absent say the same", []string{"remove", "nothing-here"}, notOurs},
		{"container id", []string{"remove", "c0old"}, notOurs},
		{"image id", []string{"remove", dkIdle}, notOurs},
		{"own name of nothing", []string{"remove", "shop-old", "shop-none"}, "name:tag"},
		{"image without a tag", []string{"remove", "shop-idle"}, "name:tag"},
		{"running container", []string{"remove", "shop-old", "shop-web-1"}, "horde docker stop shop-web-1"},
		{"image in use", []string{"remove", "shop-old", "shop-web:dev"}, "container shop-web-1 uses"},
		{"image a foreign container uses", []string{"remove", "shop-old", "shop-held:1"}, "a container that is not this project's uses image shop-held:1"},
		{"stop of an image", []string{"stop", "shop-idle:2"}, "is an image"},
		{"dash name", []string{"remove", "shop-old", "-f"}, "\"-f\""},
		{"flag", []string{"remove", "--volumes=true", "shop-old"}, "--volumes"},
		{"glob", []string{"remove", "shop-*"}, "\"shop-*\""},
		{"digest", []string{"remove", "shop-idle@sha256:idle"}, "@"},
		{"empty name", []string{"remove", ""}, "\"\""},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake, _ := dockerFake(t, "clean-up shop-*")
			code, out := docker(c.args...)
			if code != 1 || !strings.Contains(out, "docker: refused") || !strings.Contains(out, c.want) {
				t.Errorf("exit %d: %s", code, out)
			}
			if _, changes := dockerCalls(t, fake); len(changes) > 0 {
				t.Errorf("changed: %q", changes)
			}
			if rows := dockerLogRows(t); len(rows) != 1 || rows[0].Verb != c.args[0] || !strings.HasPrefix(rows[0].Result, "refused") {
				t.Errorf("log %+v", rows)
			}
		})
	}
}

func TestDockerNameOfBothRefuses(t *testing.T) {
	fake, _ := dockerFake(t, "clean-up shop-*")
	testkit.Write(t, filepath.Join(fake, "containers"), `[{"Id":"c0x","Name":"/shop-idle:2","Created":"2026-01-02T03:04:05Z"}]`)
	if code, out := docker("remove", "shop-idle:2"); code != 1 || !strings.Contains(out, "container and image") {
		t.Errorf("exit %d: %s", code, out)
	}
	if _, changes := dockerCalls(t, fake); len(changes) > 0 {
		t.Errorf("changed: %q", changes)
	}
}

func TestDockerProfileKey(t *testing.T) {
	for _, c := range []struct{ value, want string }{
		{"", "only the owner"}, {"none", "only the owner"}, {"TODO", "only the owner"}, {"TODO (default: none <!-- x -->)", "only the owner"},
		{"clean-up", "Docker"}, {"clean-up ,", "Docker"}, {"clean-up shop-*,", "Docker"}, {"cleanup shop-*", "Docker"}, {"clean-upshop-*", "Docker"},
		{"shop-*", "Docker"}, {"clean-up *", "Docker"}, {"clean-up sho*", "Docker"}, {"clean-up shop-*, a*", "Docker"},
		{"clean-up shop-?", "Docker"}, {"clean-up shop-[ab]", "Docker"}, {"clean-up shop\\*", "Docker"}, {"clean-up shop-* web-*", "Docker"}, {"clean-up -shop*", "Docker"},
	} {
		fake, _ := dockerFake(t, c.value)
		for _, args := range [][]string{{"list"}, {"stop", "shop-web-1"}, {"remove", "shop-old"}} {
			code, out := docker(args...)
			if code != 1 || !strings.Contains(out, "docker: refused") || !strings.Contains(out, c.want) {
				t.Errorf("%q %q: exit %d: %s", c.value, args, code, out)
			}
			if c.want == "only the owner" && !strings.Contains(out, "executor") {
				t.Errorf("%q: %s", c.value, out)
			}
		}
		if all, _ := dockerCalls(t, fake); len(all) > 0 {
			t.Errorf("%q: docker called: %q", c.value, all)
		}
	}
	// every project's task worktree is feature-task-<ID> (task-<ID> without a branch prefix), and compose names things after it
	for _, v := range []string{"feature-task-*", "task-*", "feature-task-one_db", "shop-*, feature-task-1-*", "feature-*", "task*"} {
		fake, _ := dockerFake(t, "clean-up "+v)
		for _, args := range [][]string{{"list"}, {"stop", "shop-web-1"}, {"remove", "shop-old"}} {
			if code, out := docker(args...); code != 1 || !strings.Contains(out, "docker: refused Docker:") || !strings.Contains(out, "every project's task worktree") {
				t.Errorf("%q %q: exit %d: %s", v, args, code, out)
			}
		}
		if all, _ := dockerCalls(t, fake); len(all) > 0 {
			t.Errorf("%q: docker called: %q", v, all)
		}
	}
	for _, v := range []string{"shop-feature-task-*", "tasks-*", "features*"} {
		dockerFake(t, "clean-up "+v)
		if code, out := docker("list"); code != 0 {
			t.Errorf("%q: exit %d: %s", v, code, out)
		}
	}
	// a registry's port is no tag
	fake, _ := dockerFake(t, "clean-up localhost:5000/shop-*, shop-*")
	testkit.Write(t, filepath.Join(fake, "images"), dockerImages("sha256:reg localhost:5000/shop-api 1", "sha256:reg2 localhost:5000/secret-api 1"))
	if code, out := docker("remove", "localhost:5000/shop-api:1"); code != 0 {
		t.Errorf("registry with a port: exit %d: %s", code, out)
	}
	if code, out := docker("remove", "localhost:5000/secret-api:1"); code != 1 || !strings.Contains(out, "not this project's") {
		t.Errorf("registry with a port, foreign: exit %d: %s", code, out)
	}
	for _, v := range []string{"shop-web:dev", "shop-web:5000", "shop-*:1", "shop*:5000/x"} {
		dockerFake(t, "clean-up "+v)
		if code, out := docker("list"); code != 1 || !strings.Contains(out, "bad pattern") {
			t.Errorf("%q: exit %d: %s", v, code, out)
		}
	}
	dockerFake(t, "clean-up shop-old, shop-web* <!-- the owner's -->")
	if code, out := docker("list"); code != 0 || !strings.Contains(out, "shop-old") || strings.Contains(out, "shop-idle") {
		t.Errorf("exit %d: %s", code, out)
	}
}

func TestDockerFailures(t *testing.T) {
	fake, _ := dockerFake(t, "clean-up shop-*")
	testkit.Write(t, filepath.Join(fake, "fail"), "container ls|Cannot connect to the Docker daemon\n")
	for _, args := range [][]string{{"list"}, {"stop", "shop-web-1"}} {
		if code, out := docker(args...); code != 1 || !strings.Contains(out, "Cannot connect") || strings.Contains(out, "second line") || strings.Count(out, "\n") != 1 {
			t.Errorf("%q: exit %d: %s", args, code, out)
		}
	}
	// a failure in the middle says what is done and what was not tried
	testkit.Write(t, filepath.Join(fake, "fail"), "rmi|conflict: in use\n")
	code, out := docker("remove", "shop-old", "shop-idle:2", "shop-api:1")
	if code != 1 || !strings.Contains(out, "removed shop-old") || !strings.Contains(out, "failed shop-idle:2: docker refused it") || !strings.Contains(out, "not tried: shop-api:1") {
		t.Errorf("exit %d: %s", code, out)
	}
	rows := dockerLogRows(t)
	if len(rows) != 2 || !strings.HasPrefix(rows[1].Result, "failed") || !strings.Contains(rows[1].Result, "done: shop-old") {
		t.Errorf("log %+v", rows)
	}
	// an answer that is not docker's JSON is no answer
	testkit.Write(t, filepath.Join(fake, "fail"), "nothing|")
	testkit.Write(t, filepath.Join(fake, "images"), "shop-idle 2\n")
	if code, out := docker("remove", "shop-old"); code != 1 || !strings.Contains(out, "docker: failed") {
		t.Errorf("exit %d: %s", code, out)
	}
	bin := t.TempDir()
	if err := os.Symlink(testkit.RealGit, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if code, out := docker("list"); code != 1 || !strings.Contains(out, "not found") || strings.Count(out, "\n") != 1 {
		t.Errorf("no docker: exit %d: %s", code, out)
	}
}

func TestDockerActsOnOwnRepositoryOnly(t *testing.T) {
	fake, main := dockerFake(t, "clean-up shop-*")
	t.Setenv(beckRepoEnv, t.TempDir())
	if code, out := docker("remove", "shop-old"); code != 1 || !strings.Contains(out, "not your repository") {
		t.Errorf("exit %d: %s", code, out)
	}
	if all, _ := dockerCalls(t, fake); len(all) > 0 {
		t.Errorf("docker called: %q", all)
	}
	t.Setenv(beckRepoEnv, main)
	t.Chdir(filepath.Join(filepath.Dir(main), "wt")) // a worktree reads the main checkout's profile
	if code, out := docker("remove", "shop-old"); code != 0 {
		t.Errorf("worktree: exit %d: %s", code, out)
	}
}

func TestDockerUsage(t *testing.T) {
	fake, _ := dockerFake(t, "clean-up shop-*")
	for _, args := range [][]string{{}, {"stop"}, {"remove"}, {"list", "x"}, {"prune"}, {"rm", "shop-old"}} {
		if code, out := docker(args...); code != 64 || !strings.Contains(out, "usage: horde docker") {
			t.Errorf("%q: exit %d: %s", args, code, out)
		}
	}
	if all, _ := dockerCalls(t, fake); len(all) > 0 {
		t.Errorf("docker called: %q", all)
	}
}

func TestProfileSetDockerIsTheOwners(t *testing.T) {
	main, p := profileSetRepo(t, "# p\nDocker: clean-up shop-*\n")
	for _, args := range [][]string{{"Docker", "clean-up shop-*, secret-*"}, {"docker", "clean-up x"}, {"- Docker (x)", "None"}, {"Docker", "TODO"}} {
		if code, out := profileSet(main, args...); code != 1 || !strings.Contains(out, "refused Docker") {
			t.Errorf("%q: exit %d: %s", args, code, out)
		}
	}
	if code, out := profileSet(main, "Docker", "none"); code != 0 {
		t.Fatalf("none: exit %d: %s", code, out)
	}
	if got := testkit.Read(t, p); got != "# p\nDocker: none\n" {
		t.Errorf("profile %q", got)
	}
}

func TestBeckDockerAccess(t *testing.T) {
	var entries []string
	for _, c := range beckExcluded {
		if strings.Contains(c, "docker") {
			entries = append(entries, c)
		}
	}
	if !slices.Equal(entries, []string{"horde docker *"}) {
		t.Errorf("excluded %q", entries)
	}
	if v := profileField(profileMD, "Docker"); v != "none" {
		t.Errorf("template default %q", v)
	}
	newBeckFake(t)
	for _, c := range []struct {
		line string
		open bool
	}{{"", false}, {"Docker: none\n", false}, {"Docker: clean-up *\n", false}, {"Docker: clean-up shop-*\n", true}} {
		p, err := beckPrepare(beckRepo(t, beckOn+c.line), false, false)
		if err != nil {
			t.Fatal(err)
		}
		role := testkit.Read(t, p.role)
		named := strings.Contains(role, "horde docker list") && strings.Contains(role, "horde docker stop") && strings.Contains(role, "horde docker remove")
		if closed := strings.Contains(role, "Docker is closed"); named != c.open || closed == c.open {
			t.Errorf("%q: commands named %v, closed %v:\n%s", c.line, named, closed, role)
		}
	}
}

const dkTaskPatterns = "clean-up shop-*, shop-task-*"

func TestDockerListVolumesAndNetworks(t *testing.T) {
	dockerFake(t, dkTaskPatterns)
	code, out := docker("list")
	if code != 0 || !strings.Contains(out, " 3 volumes, 5 networks") {
		t.Fatalf("exit %d: %s", code, out)
	}
	for name, free := range map[string]bool{"shop-task-1_db": false, "shop-task-1_free": true, "shop-task-1_default": false, "shop-task-1_net": true, "shop-task-1_renamed": false} {
		line := ""
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, name+" ") {
				line = l
			}
		}
		if line == "" || strings.Contains(line, "not used by a container") != free {
			t.Errorf("%s: line %q, want free %v", name, line, free)
		}
	}
	for _, bad := range []string{"secret", "0123abcd", "shop-wide", "shop-lan", "bridge", "volumes and networks need"} {
		if strings.Contains(out, bad) {
			t.Errorf("list says %q:\n%s", bad, out)
		}
	}
}

func TestDockerRemoveVolumeAndNetwork(t *testing.T) {
	fake, _ := dockerFake(t, dkTaskPatterns)
	code, out := docker("remove", "shop-task-1_free", "shop-task-1_net")
	if code != 0 || !strings.Contains(out, "removed shop-task-1_free: volume removed for good") || !strings.Contains(out, "removed shop-task-1_net\n") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if _, changes := dockerCalls(t, fake); !slices.Equal(changes, []string{"volume rm shop-task-1_free", "network rm n0free"}) {
		t.Errorf("calls %q", changes)
	}
	if rows := dockerLogRows(t); len(rows) != 1 || rows[0].Result != "done; shop-task-1_free: volume removed for good" {
		t.Errorf("log %+v", rows)
	}
	// a volume that went before a later failure is in the row too
	testkit.Write(t, filepath.Join(fake, "fail"), "network rm|error while removing network: has active endpoints (name:\"secret-db\" id:\"c0alien\")\n")
	if code, out := docker("remove", "shop-task-1_free", "shop-task-1_net"); code != 1 || !strings.Contains(out, "failed shop-task-1_net: docker refused it") || strings.Contains(out, "secret-db") {
		t.Errorf("exit %d: %s", code, out)
	}
	if rows := dockerLogRows(t); len(rows) != 2 || !strings.HasPrefix(rows[1].Result, "failed") || !strings.HasSuffix(rows[1].Result, "shop-task-1_free: volume removed for good") {
		t.Errorf("log %+v", rows)
	}
}

func TestDockerVolumeAndNetworkRefusals(t *testing.T) {
	for _, c := range []struct {
		name, patterns string
		args           []string
		want           string
	}{
		{"used volume", dkTaskPatterns, []string{"shop-task-1_free", "shop-task-1_db"}, "container shop-web-1 uses volume shop-task-1_db"},
		{"volume with a tag", dkTaskPatterns, []string{"shop-task-1_net", "shop-task-1_free:x"}, "no container"},
		{"used network", dkTaskPatterns, []string{"shop-task-1_free", "shop-task-1_default"}, "container shop-web-1 uses network shop-task-1_default"},
		{"network known by id only", dkTaskPatterns, []string{"shop-task-1_free", "shop-task-1_renamed"}, "a container that is not this project's uses network shop-task-1_renamed"},
		{"network with an endpoint", dkTaskPatterns, []string{"shop-task-1_free", "shop-task-1_end"}, "network shop-task-1_end has an endpoint"},
		{"two networks of one name", dkTaskPatterns, []string{"shop-task-1_free", "shop-task-dup"}, "several"},
		{"volume and network", dkTaskPatterns, []string{"shop-task-1_free", "shop-task-twin"}, "volume and network"},
		{"volume, wide pattern", dkTaskPatterns, []string{"shop-task-1_free", "shop-wide"}, "task-"},
		{"network, wide pattern", dkTaskPatterns, []string{"shop-task-1_free", "shop-lan"}, "task-"},
		{"task- after the star", "clean-up shop-*task-*", []string{"shop-task-1_free"}, "before its first *"},
		{"foreign volume", dkTaskPatterns, []string{"shop-task-1_free", "secret_data"}, "not this project's"},
		{"foreign network", dkTaskPatterns, []string{"shop-task-1_free", "secret_default"}, "not this project's"},
		{"default network", dkTaskPatterns, []string{"shop-task-1_free", "bridge"}, "not this project's"},
		{"default network by name", "clean-up shop-task-*, bridge, host, none", []string{"shop-task-1_free", "host"}, "task-"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake, _ := dockerFake(t, c.patterns)
			code, out := docker(append([]string{"remove"}, c.args...)...)
			if code != 1 || !strings.Contains(out, "docker: refused") || !strings.Contains(out, c.want) || strings.Contains(out, "secret-lb") {
				t.Errorf("exit %d: %s", code, out)
			}
			if _, changes := dockerCalls(t, fake); len(changes) > 0 {
				t.Errorf("changed: %q", changes)
			}
		})
	}
}

// One volume and one network are held by a stopped container; docker itself would remove such a network.
func TestDockerHeldByStoppedContainer(t *testing.T) {
	fake, _ := dockerFake(t, dkTaskPatterns)
	testkit.Write(t, filepath.Join(fake, "networks"), dockerNames("n0free shop-task-1_net"))
	if code, out := docker("remove", "shop-task-1_net", "shop-task-1_held"); code != 1 || !strings.Contains(out, "container shop-old uses volume shop-task-1_held") {
		t.Errorf("volume: exit %d: %s", code, out)
	}
	testkit.Write(t, filepath.Join(fake, "networks"), dockerNames("n0held shop-task-1_held"))
	testkit.Write(t, filepath.Join(fake, "volumes"), dockerNames("- shop-task-1_free"))
	if code, out := docker("remove", "shop-task-1_free", "shop-task-1_held"); code != 1 || !strings.Contains(out, "container shop-old uses network shop-task-1_held") {
		t.Errorf("network: exit %d: %s", code, out)
	}
	if _, changes := dockerCalls(t, fake); len(changes) > 0 {
		t.Errorf("changed: %q", changes)
	}
	// a container made on the network after the check keeps it
	testkit.Write(t, filepath.Join(fake, "networks"), dockerNames("n0late shop-task-1_late"))
	testkit.Write(t, filepath.Join(fake, "containers.2"), `[{"Id":"c0new","Name":"/shop-new","Created":"2026-01-02T03:04:05Z","NetworkSettings":{"Networks":{"shop-task-1_late":{"NetworkID":""}}}}]`)
	if code, out := docker("remove", "shop-task-1_late"); code != 1 || !strings.Contains(out, "container shop-new uses network") {
		t.Errorf("late: exit %d: %s", code, out)
	}
	if _, changes := dockerCalls(t, fake); len(changes) > 0 {
		t.Errorf("late: changed: %q", changes)
	}
}

func TestDockerTaskPatterns(t *testing.T) {
	got := dockerTaskPatterns([]string{"shop-*", "shop-task-*", "shop_task-1_db", "shop-subtask-*", "multitask-*", "shop-*task-*"})
	if want := []string{"shop-task-*", "shop_task-1_db"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// What changed between the check and the removal: a second tag keeps its image, a volume made anew stays.
func TestDockerRemoveLooksAgain(t *testing.T) {
	fake, _ := dockerFake(t, dkTaskPatterns)
	testkit.Write(t, filepath.Join(fake, "images.2"), dockerImages(dkIdle+" shop-idle 2", dkIdle+" shop-idle 3"))
	if code, out := docker("remove", "shop-idle:2"); code != 0 {
		t.Errorf("exit %d: %s", code, out)
	}
	if _, changes := dockerCalls(t, fake); !slices.Equal(changes, []string{"rmi --no-prune shop-idle:2"}) {
		t.Errorf("calls %q", changes)
	}
	fake, _ = dockerFake(t, dkTaskPatterns)
	testkit.Write(t, filepath.Join(fake, "recreated"), "")
	if code, out := docker("remove", "shop-task-1_free"); code != 1 || !strings.Contains(out, "made anew") {
		t.Errorf("volume: exit %d: %s", code, out)
	}
	if _, changes := dockerCalls(t, fake); len(changes) > 0 {
		t.Errorf("volume: changed %q", changes)
	}
}

// docker's text on a removal can name what uses the thing, and its text on a vanished container an id: neither is shown or logged.
func TestDockerWithholdsForeignNames(t *testing.T) {
	for call, name := range map[string]string{"rmi": "shop-idle:2", "volume rm": "shop-task-1_free", "network rm": "shop-task-1_net", "container inspect": "shop-old"} {
		fake, _ := dockerFake(t, dkTaskPatterns)
		testkit.Write(t, filepath.Join(fake, "fail"), call+"|Error: No such container: used by secret-db c0alien\n")
		code, out := docker("remove", name)
		if code != 1 || !strings.Contains(out, "docker: failed") || strings.Contains(out, "secret-db") || strings.Contains(out, "c0alien") {
			t.Errorf("%s: exit %d: %s", call, code, out)
		}
		if rows := dockerLogRows(t); len(rows) != 1 || strings.Contains(rows[0].Result, "secret-db") {
			t.Errorf("%s: log %+v", call, rows)
		}
	}
}

// docker deletes a container started with --rm when it stops, its anonymous volumes with it, and keeps the named ones
// (probed 2026-12-22): the first refuses, the second is said. One that never started stays, so neither applies.
func TestDockerStopOfAutoRemoved(t *testing.T) {
	for _, c := range []struct {
		running      bool
		volume, want string
		code         int
	}{
		{true, strings.Repeat("0a", 32), "anonymous volume", 1},
		{true, "shop-task-1_db", "docker removes the container too", 0},
		{false, strings.Repeat("0a", 32), "", 0},
	} {
		fake, _ := dockerFake(t, dkTaskPatterns)
		dockerEdit(t, fake, func(cs []map[string]any) {
			cs[0]["HostConfig"] = map[string]any{"AutoRemove": true}
			cs[0]["State"] = map[string]any{"Running": c.running}
			cs[0]["Mounts"] = dockerVolumes(c.volume)
		})
		code, out := docker("stop", "shop-web-1")
		if code != c.code || !strings.Contains(out, c.want) || !c.running && strings.Contains(out, "--rm") {
			t.Errorf("%s: exit %d: %s", c.volume, code, out)
		}
		if _, changes := dockerCalls(t, fake); len(changes) != 1-c.code {
			t.Errorf("%s: calls %q", c.volume, changes)
		}
		if rows := dockerLogRows(t); len(rows) != 1 || !strings.Contains(rows[0].Result, c.want) {
			t.Errorf("%s: log %+v", c.volume, rows)
		}
	}
}

// A container's unnamed volumes go with it; what docker kept (a named one, one that another container holds, one mounted
// by its name; probed 2026-12-25) is not reported as gone: the volumes left are read after the removal, a failed one too. One left without a container is told.
func TestDockerRemoveTakesUnnamedVolumes(t *testing.T) {
	a, b := strings.Repeat("0a", 32), strings.Repeat("1b", 32)
	const held = "- shop-task-1_held"
	all := dockerNames("- "+a, "- "+b, held)
	old, web := "container rm -v c0old", "container rm -v c0web"
	for _, c := range []struct {
		name     string
		old, web []any             // mounts
		after    map[string]string // files of the fake: what docker holds after a removal
		fail     string            // docker's error on container rm
		args     []string
		calls    []string
		notes    []string // of the answer and the log row, in order
	}{
		{"unnamed and named", dockerVolumes(a, "shop-task-1_held"), nil, map[string]string{"volumes.c0old": dockerNames("- "+b, held)}, "",
			[]string{"shop-old"}, []string{old}, []string{"shop-old: 1 unnamed volume removed for good"}},
		{"two unnamed, none left", dockerVolumes(a, b), nil, map[string]string{"volumes.c0old": ""}, "",
			[]string{"shop-old"}, []string{old}, []string{"shop-old: 2 unnamed volumes removed for good"}},
		{"named only", dockerVolumes("shop-task-1_held"), nil, nil, "", []string{"shop-old"}, []string{old}, nil},
		{"docker kept it", dockerVolumes(a), nil, nil, "",
			[]string{"shop-old"}, []string{old}, []string{"shop-old: 1 unnamed volume left behind, held by no container"}},
		{"one gone, one kept", dockerVolumes(a, b), nil, map[string]string{"volumes.c0old": dockerNames("- "+b, held)}, "",
			[]string{"shop-old"}, []string{old}, []string{"shop-old: 1 unnamed volume removed for good, 1 unnamed volume left behind, held by no container"}},
		{"kept, containers unreadable after", dockerVolumes(a), nil, map[string]string{"containers.c0old": "{"}, "",
			[]string{"shop-old"}, []string{old}, []string{"shop-old: 1 unnamed volume left behind, docker did not say whether a container holds it"}},
		{"each its own", dockerVolumes(a), dockerVolumes(b), map[string]string{"volumes.c0old": dockerNames("- "+b, held), "volumes.c0web": dockerNames(held)}, "",
			[]string{"shop-old", "shop-web-1"}, []string{old, web},
			[]string{"shop-old: 1 unnamed volume removed for good", "shop-web-1: 1 unnamed volume removed for good"}},
		{"no answer, volume still there", dockerVolumes(a), nil, nil, "killed",
			[]string{"shop-old"}, []string{old}, []string{"shop-old: 1 unnamed volume may still go for good: docker gave no answer"}},
		{"shared by two that both go", dockerVolumes(a), dockerVolumes(a), map[string]string{"volumes.c0web": dockerNames("- "+b, held)}, "",
			[]string{"shop-old", "shop-web-1"}, []string{old, web}, []string{"shop-web-1: 1 unnamed volume removed for good"}},
		{"failed after the volume went", dockerVolumes(a), nil, map[string]string{"volumes.c0old": dockerNames("- "+b, held)}, "Error: driver failed",
			[]string{"shop-old"}, []string{old}, []string{"shop-old: 1 unnamed volume removed for good"}},
		{"failed, volume still there", dockerVolumes(a), nil, nil, "Error: driver failed", []string{"shop-old"}, []string{old}, nil},
		{"no answer, held by another", dockerVolumes(a), dockerVolumes(a), nil, "killed", []string{"shop-old"}, []string{old}, nil},
		{"no answer, its other holder went before", dockerVolumes(a), dockerVolumes(a), nil, "killed",
			[]string{"shop-old", "shop-web-1"}, []string{old, web}, []string{"shop-web-1: 1 unnamed volume may still go for good: docker gave no answer"}},
		{"volumes unreadable after", dockerVolumes(a), nil, map[string]string{"volumes.c0old": "{}\n"}, "",
			[]string{"shop-old"}, []string{old}, []string{"shop-old: its unnamed volumes may be gone for good: docker did not list the volumes after the removal"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake, _ := dockerFake(t, "clean-up shop-*") // no task pattern needed
			testkit.Write(t, filepath.Join(fake, "volumes"), all)
			dockerEdit(t, fake, func(cs []map[string]any) {
				cs[1]["Mounts"], cs[0]["Mounts"], cs[0]["State"] = c.old, c.web, map[string]any{"Running": false}
			})
			for name, text := range c.after {
				testkit.Write(t, filepath.Join(fake, name), text)
			}
			result := "done"
			if c.fail != "" {
				testkit.Write(t, filepath.Join(fake, "fail"), c.calls[len(c.calls)-1]+"|"+c.fail+"\n") // the last removal
				result = "failed " + c.args[len(c.args)-1] + ": " + strings.Replace(c.fail, "killed", "signal: killed", 1)
				if len(c.args) > 1 {
					result += "; done: " + c.args[0]
				}
			}
			code, out := docker(append([]string{"remove"}, c.args...)...)
			if (code != 0) != (c.fail != "") || strings.Count(out, "unnamed") != strings.Count(strings.Join(c.notes, ""), "unnamed") || strings.Contains(out, a) || strings.Contains(out, b) {
				t.Errorf("exit %d: %s", code, out)
			}
			for _, n := range c.notes {
				if !strings.Contains(out, n+"\n") {
					t.Errorf("answer lacks %q: %s", n, out)
				}
			}
			if _, changes := dockerCalls(t, fake); !slices.Equal(changes, c.calls) {
				t.Errorf("calls %q, want %q", changes, c.calls)
			}
			if rows := dockerLogRows(t); len(rows) != 1 || rows[0].Result != strings.Join(append([]string{result}, c.notes...), "; ") {
				t.Errorf("log %+v", rows)
			}
		})
	}
}
