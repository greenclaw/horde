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
// text before "|" in fail. images.2, when a test writes it, answers every image listing after the first.
func dockerFake(t *testing.T, value string) (fake, main string) {
	t.Helper()
	text := "# p\n"
	if value != "" {
		text += "Docker: " + value + "\n"
	}
	main, _ = profileSetRepo(t, text)
	fake = t.TempDir()
	container := func(id, name, image, ref string, running bool) map[string]any {
		status := "exited"
		if running {
			status = "running"
		}
		return map[string]any{"Id": id, "Name": "/" + name, "Image": image, "Created": time.Now().Add(-50 * time.Hour).Format(time.RFC3339Nano),
			"State": map[string]any{"Status": status, "Running": running},
			// every container has the project's compose label, the foreign ones too: a base image hands it down
			"Config": map[string]any{"Image": ref, "Labels": map[string]string{"com.docker.compose.project": "shop"}}}
	}
	cs, err := json.Marshal([]any{
		container("c0web", "shop-web-1", "sha256:app", "shop-web:dev", true),
		container("c0old", "shop-old", "sha256:gone", "sha256:gone", false),
		container("c0alien", "secret-db", "sha256:alien", "secret:1", true),
		container("c0like", "myshop-web", "sha256:held", "shop-held:1", false),
	})
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(fake, "ids"), "c0web\nc0old\nc0alien\nc0like\n")
	testkit.Write(t, filepath.Join(fake, "containers"), string(cs))
	testkit.Write(t, filepath.Join(fake, "images"), dockerImages(
		"sha256:app shop-web dev", dkTwo+" shop-api 1", dkTwo+" secret-api 1", dkIdle+" shop-idle 2", "sha256:held shop-held 1",
		"sha256:alien secret 1", "sha256:like myshop-web 1", "sha256:org shop-org/tool 1", "sha256:none <none> <none>", "sha256:dig shop-dig <none>"))
	bin := t.TempDir()
	testkit.Executable(t, filepath.Join(bin, "docker"), `#!/bin/sh
cd "$FAKE_DOCKER" || exit 9
echo "$*" >> calls
if [ -f fail ]; then
  what=$(cut -d'|' -f1 fail)
  case "$*" in "$what"*) cut -d'|' -f2 fail >&2; echo second line >&2; exit 1;; esac
fi
case "$1 $2" in
'container ls') cat ids;;
'container inspect')
  if [ -f race ]; then rm race; echo '[]'; echo 'Error response from daemon: No such container: c0gone' >&2; exit 1; fi
  cat containers;;
'image ls') if [ -f listed ] && [ -f images.2 ]; then cat images.2; else touch listed; cat images; fi;;
esac
`)
	t.Setenv("FAKE_DOCKER", fake)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(main)
	return fake, main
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
		if !strings.HasPrefix(l, "container ls ") && !strings.HasPrefix(l, "container inspect ") && !strings.HasPrefix(l, "image ls ") {
			changes = append(changes, l)
		}
		for _, w := range strings.Fields(l) {
			if slices.Contains([]string{"-f", "--force", "-v", "--volumes", "prune", "run", "exec", "build"}, w) {
				t.Errorf("docker called with %q", l)
			}
		}
	}
	return all, changes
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
		"others, not shown: 2 containers, 3 images, 2 untagged images"} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"secret", "myshop", "shop-org", "shop-dig"} {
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
	if want := []string{"container stop c0web", "container rm c0old", "rmi --no-prune sha256:idle"}; !slices.Equal(changes, want) {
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
	if code, out := docker("remove", "shop-idle:2"); code != 1 || !strings.Contains(out, "both a container and an image") {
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
	if code != 1 || !strings.Contains(out, "removed shop-old") || !strings.Contains(out, "shop-idle:2: conflict: in use") || !strings.Contains(out, "not tried: shop-api:1") {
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
