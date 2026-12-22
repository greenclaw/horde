package horde

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

// horde docker: a dispatcher sees, stops and removes what its executors left in Docker, which every project on the machine
// shares. Whose a thing is, its name alone says (the owner's patterns, profile key Docker): a compose label comes down from
// a base image, so it proves nothing (2026-12-22). What is not this project's is never named, only counted: another
// project's name may cross the work/personal boundary.

const dockerUsage = "usage: horde docker list | stop <container>... | remove <container or image name:tag>..."

const (
	dockerLimit     = 30 * time.Second
	dockerStopLimit = 60 * time.Second // docker itself waits 10 s before it kills
)

var (
	dockerPatternRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./*-]*$`)
	dockerNameRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./:-]*$`)
)

type dockerContainer struct {
	ID, Name string
	Image    string // the image's id
	Created  time.Time
	State    struct {
		Status  string
		Running bool // true while paused or restarting too
	}
	Config struct{ Image string }
}

func (c dockerContainer) name() string { return strings.TrimPrefix(c.Name, "/") }

// dockerImage is one name of an image; an image without one has a row with <none>.
type dockerImage struct{ ID, Repository, Tag, Size string }

func (i dockerImage) name() string { return i.Repository + ":" + i.Tag }

func (i dockerImage) untagged() bool { return i.Repository == "<none>" || i.Tag == "<none>" }

// dockerTarget is a checked name of a stop or remove.
type dockerTarget struct {
	name, id      string
	image, shared bool // shared: the image has other names, so only this one goes
}

func runDocker(args []string, stdout, stderr io.Writer) int {
	if !(len(args) == 1 && args[0] == "list" || len(args) > 1 && (args[0] == "stop" || args[0] == "remove")) {
		fmt.Fprintln(stderr, dockerUsage)
		return 64
	}
	var names []string
	for _, n := range args[1:] {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	main, err := beckMain(".")
	if err != nil {
		fmt.Fprintln(stdout, "docker: refused", err)
		return 1
	}
	code, result := 0, "done"
	if err := dockerDo(main, args[0], names, stdout); err != nil {
		code, result = 1, err.Error()
		fmt.Fprintln(stdout, "docker:", result)
	}
	if args[0] != "list" {
		if err := dockerLog(main, args[0], names, result); err != nil {
			fmt.Fprintln(stdout, "docker: the dispatcher log row failed:", err)
			return 1
		}
	}
	return code
}

// dockerDo runs one command. Its error starts with "refused" when nothing was changed because a check said no, and with
// "failed" when docker did.
func dockerDo(main, verb string, names []string, stdout io.Writer) error {
	// horde docker runs outside the dispatcher's sandbox: without this another repository's patterns would be at hand
	if own := os.Getenv(beckRepoEnv); own != "" && !repo.SamePath(own, main) {
		return fmt.Errorf("refused %s is not your repository (%s is %s)", main, beckRepoEnv, own)
	}
	profile := filepath.Join(main, ".horde", "profile.md")
	data, err := os.ReadFile(profile)
	if err != nil {
		return fmt.Errorf("refused no %s: run horde init first", profile)
	}
	patterns, err := dockerPatterns(string(data))
	if err != nil {
		return fmt.Errorf("refused %v (%s)", err, profile)
	}
	var foreign []string
	for _, n := range names {
		if !dockerNameRe.MatchString(n) {
			return fmt.Errorf("refused %q is not a container name or an image name:tag; options, ids and globs are not taken", n)
		}
		if !dockerOwn(patterns, dockerRepository(n)) {
			foreign = append(foreign, n)
		}
	}
	if len(foreign) > 0 { // said before docker is asked: whether such a name exists is not told either
		return fmt.Errorf("refused not this project's: %s", strings.Join(foreign, ", "))
	}
	containers, err := dockerContainers()
	if err != nil {
		return fmt.Errorf("failed %w", err)
	}
	images, err := dockerImageNames()
	if err != nil {
		return fmt.Errorf("failed %w", err)
	}
	if verb == "list" {
		return dockerList(patterns, containers, images, stdout)
	}
	var targets []dockerTarget
	for _, n := range names {
		t, err := dockerCheck(patterns, verb, n, containers, images)
		if err != nil {
			return fmt.Errorf("refused %v", err)
		}
		targets = append(targets, t)
	}
	for i, t := range targets {
		if err := dockerAct(verb, t); err != nil {
			why := fmt.Sprintf("failed %s: %v", t.name, err)
			if i > 0 {
				why += "; done: " + strings.Join(names[:i], ", ")
			}
			if i+1 < len(names) {
				why += "; not tried: " + strings.Join(names[i+1:], ", ")
			}
			return errors.New(why)
		}
		fmt.Fprintf(stdout, "docker: %s %s\n", map[string]string{"stop": "stopped", "remove": "removed"}[verb], t.name)
	}
	return nil
}

// dockerPatterns are the name patterns of the profile's Docker key; an error says why the commands are closed.
func dockerPatterns(profile string) ([]string, error) {
	v := profileField(profile, "Docker")
	if v == "" || strings.EqualFold(v, "none") || strings.HasPrefix(v, "TODO") {
		return nil, errors.New("Docker is not opened in the profile: only the owner sets the key Docker (clean-up <pattern>[, <pattern>...]); meanwhile an executor can do the clean-up")
	}
	list, ok := strings.CutPrefix(v, "clean-up ")
	if !ok {
		return nil, fmt.Errorf("Docker: %q is neither none nor clean-up <pattern>[, <pattern>...]", v)
	}
	var out []string
	for _, p := range strings.Split(list, ",") {
		p = strings.Trim(strings.TrimSpace(p), "`")
		if star := strings.IndexByte(p, '*'); !dockerPatternRe.MatchString(p) || star >= 0 && star < 4 {
			return nil, fmt.Errorf("Docker: bad pattern %q: a name of letters, digits, _ . / - with * as the only wildcard and at least 4 characters before the first *", p)
		}
		out = append(out, p)
	}
	return out, nil
}

// dockerOwn tells whether name (a container's, or an image's repository without the tag) is this project's. A * does not
// cross a "/": shop-* is not shop-x/tool, a repository under another account.
func dockerOwn(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool {
		ok, _ := path.Match(p, name)
		return ok
	})
}

// dockerRepository is an image name without its tag; the ":" of a registry's port is no tag. A container name has no ":".
func dockerRepository(name string) string {
	if i := strings.LastIndexByte(name, ':'); i > strings.LastIndexByte(name, '/') {
		return name[:i]
	}
	return name
}

// dockerCheck finds what name is and says why verb may not touch it.
func dockerCheck(patterns []string, verb, name string, containers []dockerContainer, images []dockerImage) (dockerTarget, error) {
	c := slices.IndexFunc(containers, func(c dockerContainer) bool { return c.name() == name })
	i := slices.IndexFunc(images, func(i dockerImage) bool { return !i.untagged() && i.name() == name })
	switch {
	case c >= 0 && i >= 0:
		return dockerTarget{}, fmt.Errorf("%s is both a container and an image", name)
	case c >= 0:
		if verb == "remove" && containers[c].State.Running {
			return dockerTarget{}, fmt.Errorf("%s is running: horde docker stop %s first", name, name)
		}
		return dockerTarget{name: name, id: containers[c].ID}, nil
	case i < 0:
		return dockerTarget{}, fmt.Errorf("no container or image %s (an image is given as name:tag)", name)
	case verb == "stop":
		return dockerTarget{}, fmt.Errorf("%s is an image: stop takes containers", name)
	}
	id := images[i].ID
	for _, c := range containers {
		switch {
		case c.Image != id:
		case dockerOwn(patterns, c.name()):
			return dockerTarget{}, fmt.Errorf("container %s uses image %s: remove it first, in a call of its own", c.name(), name)
		default:
			return dockerTarget{}, fmt.Errorf("a container that is not this project's uses image %s: leave the image", name)
		}
	}
	shared := slices.ContainsFunc(images, func(o dockerImage) bool { return o.ID == id && o.Repository != "<none>" && o != images[i] })
	return dockerTarget{name: name, id: id, image: true, shared: shared}, nil
}

// dockerAct acts on the id that was checked, so a name taken over in between redirects nothing, and never with force:
// docker's own refusal (started meanwhile, in use) stands. A shared image is named by name, since its id means all names.
func dockerAct(verb string, t dockerTarget) error {
	var err error
	switch {
	case verb == "stop":
		_, err = dockerRun(dockerStopLimit, "container", "stop", t.id)
	case !t.image:
		_, err = dockerRun(dockerLimit, "container", "rm", t.id)
	case !t.shared:
		_, err = dockerRun(dockerLimit, "rmi", "--no-prune", t.id)
	default:
		images, lerr := dockerImageNames()
		if lerr != nil {
			return lerr
		}
		if !slices.ContainsFunc(images, func(i dockerImage) bool { return i.name() == t.name && i.ID == t.id }) {
			return errors.New("the name is gone or names another image now")
		}
		_, err = dockerRun(dockerLimit, "rmi", "--no-prune", t.name)
	}
	return err
}

func dockerList(patterns []string, containers []dockerContainer, images []dockerImage, stdout io.Writer) error {
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	used, own, tagged, untagged := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	others := 0
	fmt.Fprintf(w, "docker: containers of this project (%s)\n", strings.Join(patterns, ", "))
	for _, c := range containers {
		if !dockerOwn(patterns, c.name()) {
			others++
			continue
		}
		used[c.Image] = true
		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n", c.name(), c.State.Status, c.Config.Image, dockerAge(time.Since(c.Created)))
	}
	fmt.Fprintln(w, "docker: images of this project")
	for _, i := range images {
		switch {
		case i.untagged():
			untagged[i.ID] = true
		case !dockerOwn(patterns, i.Repository):
			tagged[i.ID] = true
		default:
			own[i.ID] = true
			use := "not used by an own container"
			if used[i.ID] {
				use = "used by an own container"
			}
			fmt.Fprintf(w, "  %s\t%s\t%s\n", i.name(), i.Size, use)
		}
	}
	count := func(ids map[string]bool, known ...map[string]bool) (n int) {
		for id := range ids {
			if !slices.ContainsFunc(known, func(k map[string]bool) bool { return k[id] }) {
				n++
			}
		}
		return n
	}
	fmt.Fprintf(w, "docker: others, not shown: %d containers, %d images, %d untagged images\n", others, count(tagged, own), count(untagged, own, tagged))
	return w.Flush()
}

func dockerAge(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// dockerContainers are all containers. One that is removed between the two calls fails the whole inspect: read again.
func dockerContainers() (out []dockerContainer, err error) {
	for try := 0; try < 3; try++ {
		var ids, text string
		if ids, err = dockerRun(dockerLimit, "container", "ls", "-a", "-q", "--no-trunc"); err != nil || ids == "" {
			return nil, err
		}
		if text, err = dockerRun(dockerLimit, append([]string{"container", "inspect"}, strings.Fields(ids)...)...); err == nil {
			if err = json.Unmarshal([]byte(text), &out); err == nil && slices.ContainsFunc(out, func(c dockerContainer) bool { return c.ID == "" }) {
				err = errors.New("docker container inspect gave a container without an id")
			}
			return out, err
		}
		if !strings.Contains(strings.ToLower(err.Error()), "no such container") {
			break
		}
	}
	return nil, err
}

// dockerImageNames are the names of all images, one row each, untagged images included (-a: docker 29 hides them).
func dockerImageNames() (out []dockerImage, err error) {
	text, err := dockerRun(dockerLimit, "image", "ls", "-a", "--no-trunc", "--format", "json")
	if err != nil {
		return nil, err
	}
	for _, l := range strings.Split(text, "\n") {
		if l == "" {
			continue
		}
		var i dockerImage
		if err := json.Unmarshal([]byte(l), &i); err != nil || i.ID == "" {
			return nil, errors.New("docker image ls gave a line that is not an image's JSON")
		}
		out = append(out, i)
	}
	return out, nil
}

// dockerRun runs docker; its error is one line, docker's first error line when it printed one, without the arguments.
func dockerRun(limit time.Duration, args ...string) (string, error) {
	out, err := repo.DoneRunFor(limit, nil, "", "docker", args...)
	if err == nil {
		return out, nil
	}
	why := errors.Unwrap(err).Error()
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		why = string(ee.Stderr)
	}
	why, _, _ = strings.Cut(strings.TrimSpace(why), "\n")
	return "", errors.New(why)
}

// dockerLog appends a docker row to <data dir>/beck/log.jsonl: every stop and remove, refused ones too.
func dockerLog(main, verb string, names []string, result string) error {
	data, err := repo.DataDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(data, "beck")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	row, _ := json.Marshal(struct {
		Time   string   `json:"time"`
		Repo   string   `json:"repo"`
		Event  string   `json:"event"`
		Verb   string   `json:"verb"`
		Names  []string `json:"names"`
		Result string   `json:"result"`
	}{time.Now().Format(time.RFC3339), main, "docker", verb, names, result})
	return beckAppend(dir, row)
}
