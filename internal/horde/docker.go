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

const dockerUsage = "usage: horde docker list | stop <container>... | remove <container, image name:tag, volume or network>..."

const (
	// dockerLimit bounds each docker call except stop.
	dockerLimit     = 30 * time.Second
	dockerStopLimit = 60 * time.Second // docker itself waits 10 s before it kills
)

var (
	dockerPatternRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9_.-]*:[0-9]+/)?[A-Za-z0-9_./*-]*$`) // a ":" only for a registry's port
	dockerTaskRe    = regexp.MustCompile(`(?:^|[^A-Za-z0-9])task-`)                                    // the word, not the end of another one (subtask-)
	dockerNameRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./:-]*$`)
	dockerAnonRe    = regexp.MustCompile(`^[0-9a-f]{64}$`) // the name docker gives an anonymous volume
)

type dockerContainer struct {
	ID, Name string
	Image    string // the image's id
	Created  time.Time
	State    struct {
		Status  string
		Running bool // true while paused or restarting too
	}
	Config          struct{ Image string }
	HostConfig      struct{ AutoRemove bool } // docker run --rm
	Mounts          []struct{ Type, Name string }
	NetworkSettings struct {
		Networks map[string]struct{ NetworkID string } // by network name; the id is empty before the first start
	}
}

func (c dockerContainer) hasVolume(name string) bool {
	return slices.ContainsFunc(c.Mounts, func(m struct{ Type, Name string }) bool { return m.Type == "volume" && m.Name == name })
}

func (c dockerContainer) hasAnonymousVolume() bool {
	return slices.ContainsFunc(c.Mounts, func(m struct{ Type, Name string }) bool {
		return m.Type == "volume" && dockerAnonRe.MatchString(m.Name)
	})
}

// dockerUnnamedNote says what became of the unnamed volumes of the container id after its removal, which ended with
// rmErr; "" when there is nothing to tell. It asks docker again instead of foretelling it: docker keeps one that another
// container holds or that the container was given by its name, as compose does (probed 2026-12-25), and a removal that
// failed can have deleted some.
func dockerUnnamedNote(id string, containers []dockerContainer, rmErr error) string {
	had := map[string]bool{}
	for _, c := range containers {
		for _, m := range c.Mounts {
			if c.ID == id && m.Type == "volume" && dockerAnonRe.MatchString(m.Name) {
				had[m.Name] = true
			}
		}
	}
	if len(had) == 0 {
		return ""
	}
	volumes, err := dockerVolumeNames()
	if err != nil {
		return "its unnamed volumes may be gone for good: docker did not list the volumes after the removal"
	}
	var left []string
	for _, v := range volumes {
		if had[v.Name] {
			left = append(left, v.Name)
		}
	}
	var notes []string
	add := func(n int, what string) {
		if n == 1 {
			notes = append(notes, "1 unnamed volume "+what)
		} else if n > 1 {
			notes = append(notes, fmt.Sprintf("%d unnamed volumes %s", n, what))
		}
	}
	add(len(had)-len(left), "removed for good")
	free := func(now []dockerContainer) int { // how many of left no other container holds
		return len(slices.DeleteFunc(slices.Clone(left), func(v string) bool {
			return slices.ContainsFunc(now, func(c dockerContainer) bool { return c.ID != id && c.hasVolume(v) })
		}))
	}
	var said dockerSaid
	switch {
	case len(left) == 0 || errors.As(rmErr, &said): // docker refused: what is left stays with the container
	case rmErr != nil: // a timeout: docker may still be at it, so it is not asked for the containers again
		add(free(containers), "may still go for good: docker gave no answer")
	default:
		now, err := dockerContainers()
		if err != nil {
			add(len(left), "left behind, docker did not say whether a container holds it")
			break
		}
		add(free(now), "left behind, held by no container")
	}
	return strings.Join(notes, ", ")
}

func (c dockerContainer) onNetwork(n dockerNamed) bool {
	for name, at := range c.NetworkSettings.Networks {
		if name == n.Name || at.NetworkID == n.ID {
			return true
		}
	}
	return false
}

// dockerNamed is a volume (docker gives it no id) or a network.
type dockerNamed struct{ ID, Name string }

// dockerState is what docker holds at the moment of the call; volumes and networks are not read for a stop.
type dockerState struct {
	containers        []dockerContainer
	images            []dockerImage
	volumes, networks []dockerNamed
}

func (c dockerContainer) name() string { return strings.TrimPrefix(c.Name, "/") }

// dockerImage is one name of an image; an image without one has a row with <none>.
type dockerImage struct{ ID, Repository, Tag, Size string }

func (i dockerImage) name() string { return i.Repository + ":" + i.Tag }

func (i dockerImage) untagged() bool { return i.Repository == "<none>" || i.Tag == "<none>" }

// dockerTarget is a checked name of a stop or remove.
type dockerTarget struct {
	kind, name, id string // kind: container, image, volume or network
	created        string // a volume's: it has no id
	autoRemove     bool   // a container's: docker deletes it when it stops
}

// runDocker handles `horde docker list | stop <container>... | remove <container, image name:tag, volume or network>...`
// (open to a dispatcher via `horde docker *` in beckExcluded; raw docker stays sandboxed). It operates on the cwd's
// repository (with HORDE_BECK_REPO set, only that one), checks all names before the first change, never passes force
// or prune flags (-v only with a container: its unnamed volumes go too), and records every stop and remove (refused ones
// too) in <data dir>/beck/log.jsonl via dockerLog.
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
	notes, err := dockerDo(main, args[0], names, stdout)
	if err != nil {
		code, result = 1, err.Error()
		fmt.Fprintln(stdout, "docker:", result)
	}
	for _, n := range notes {
		result += "; " + n
	}
	if args[0] != "list" {
		if err := dockerLog(main, args[0], names, result); err != nil {
			fmt.Fprintln(stdout, "docker: the dispatcher log row failed:", err)
			return 1
		}
	}
	return code
}

// dockerDo runs one command on main (refusing another repo while HORDE_BECK_REPO is set, refusing foreign names before
// calling docker, checking all names before the first change, and naming done and not-tried items on partial failure).
// Its error starts with "refused" when nothing was changed because a check said no, and with "failed" when docker did;
// notes say what else went or cannot be brought back, with or without an error.
func dockerDo(main, verb string, names []string, stdout io.Writer) (notes []string, err error) {
	// horde docker runs outside the dispatcher's sandbox: without this another repository's patterns would be at hand
	if own := os.Getenv(beckRepoEnv); own != "" && !repo.SamePath(own, main) {
		return nil, fmt.Errorf("refused %s is not your repository (%s is %s)", main, beckRepoEnv, own)
	}
	profile := filepath.Join(main, ".horde", "profile.md")
	data, err := os.ReadFile(profile)
	if err != nil {
		return nil, fmt.Errorf("refused no %s: run horde init first", profile)
	}
	patterns, err := dockerPatterns(string(data))
	if err != nil {
		return nil, fmt.Errorf("refused %v (%s)", err, profile)
	}
	var foreign []string
	for _, n := range names {
		if !dockerNameRe.MatchString(n) {
			return nil, fmt.Errorf("refused %q is not a container name or an image name:tag; options, ids and globs are not taken", n)
		}
		if !dockerOwn(patterns, dockerRepository(n)) {
			foreign = append(foreign, n)
		}
	}
	if len(foreign) > 0 { // said before docker is asked: whether such a name exists is not told either
		return nil, fmt.Errorf("refused not this project's: %s", strings.Join(foreign, ", "))
	}
	st, err := dockerRead(verb)
	if err != nil {
		return nil, fmt.Errorf("failed %w", err)
	}
	if verb == "list" {
		return nil, dockerList(patterns, st, stdout)
	}
	var targets []dockerTarget
	for _, n := range names {
		t, err := dockerCheck(patterns, verb, n, st)
		if err != nil {
			return nil, fmt.Errorf("refused %v", err)
		}
		targets = append(targets, t)
	}
	for i, t := range targets {
		err := dockerAct(patterns, verb, t)
		note := ""
		if verb == "remove" && t.kind == "container" {
			note = dockerUnnamedNote(t.id, st.containers, err)
		}
		if err != nil {
			if note != "" {
				notes = append(notes, t.name+": "+note)
				fmt.Fprintln(stdout, "docker:", t.name+": "+note)
			}
			why := fmt.Sprintf("failed %s: %v", t.name, err)
			if i > 0 {
				why += "; done: " + strings.Join(names[:i], ", ")
			}
			if i+1 < len(names) {
				why += "; not tried: " + strings.Join(names[i+1:], ", ")
			}
			return notes, errors.New(why)
		}
		if verb == "remove" && t.kind == "container" { // it holds no volume any more when the next one goes
			st.containers = slices.DeleteFunc(st.containers, func(c dockerContainer) bool { return c.ID == t.id })
		}
		done := map[string]string{"stop": "stopped ", "remove": "removed "}[verb] + t.name
		switch {
		case t.kind == "volume": // nothing brings its data back
			note = "volume removed for good"
		case verb == "stop" && t.autoRemove:
			note = "started with --rm, so docker removes the container too"
		}
		if note != "" {
			notes = append(notes, t.name+": "+note)
			done += ": " + note
		}
		fmt.Fprintln(stdout, "docker:", done)
	}
	return notes, nil
}

// dockerPatterns are the name patterns of the profile's Docker key (`clean-up <pattern>[, <pattern>...]`; missing, none,
// or TODO refuses). Patterns allow [A-Za-z0-9_./*-] plus a registry `:port/`, require at least 4 characters before the
// first `*`, and reject dockerSharedNames; one bad pattern refuses every command.
func dockerPatterns(profile string) ([]string, error) {
	v := profileField(profile, "Docker")
	if v == "" || strings.EqualFold(v, "none") || strings.HasPrefix(v, "TODO") {
		return nil, errors.New("Docker is not opened in the profile: only the owner opens it, and horde profile set Docker 'clean-up <pattern>[, <pattern>...]' asks them in a window; meanwhile an executor can do the clean-up")
	}
	list, ok := strings.CutPrefix(v, "clean-up ")
	if !ok {
		return nil, fmt.Errorf("Docker: %q is neither none nor clean-up <pattern>[, <pattern>...]", v)
	}
	var out []string
	for _, p := range strings.Split(list, ",") {
		p = strings.Trim(strings.TrimSpace(p), "`")
		if star := strings.IndexByte(p, '*'); !dockerPatternRe.MatchString(p) || star >= 0 && star < 4 {
			return nil, fmt.Errorf("Docker: bad pattern %q: a name of letters, digits, _ . / - (and a registry's :port/) with * as the only wildcard and at least 4 characters before the first *", p)
		}
		literal, _, glob := strings.Cut(p, "*")
		for _, shared := range dockerSharedNames {
			if strings.HasPrefix(literal, shared) || glob && strings.HasPrefix(shared, literal) {
				return nil, fmt.Errorf("Docker: pattern %q matches what other projects own: every project's task worktree is named %s<ID>, and compose names things after the directory; put this project's own name in front", p, shared)
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// dockerSharedNames start the directory name of a task worktree in every project (agent-deck's default branch prefix, and none).
// ponytail: two literals, not worktreeBranchPrefix, which starts agent-deck on every call; another prefix is not caught.
var dockerSharedNames = []string{"feature-task-", "task-"}

// dockerOwn tells whether name (a container's, or an image's repository without the tag) is this project's. A * does not
// cross a "/": shop-* is not shop-x/tool, a repository under another account.
func dockerOwn(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool {
		ok, _ := path.Match(p, name)
		return ok
	})
}

// dockerTaskPatterns are the patterns that open volumes and networks too: only those of task trees, whose literal part
// before the first * holds "task-" (owner, 2026-12-22: a volume cannot be brought back). So docker's own networks (bridge,
// host, none) are never this project's.
func dockerTaskPatterns(patterns []string) (out []string) {
	for _, p := range patterns {
		if literal, _, _ := strings.Cut(p, "*"); dockerTaskRe.MatchString(literal) {
			out = append(out, p)
		}
	}
	return out
}

// dockerRepository is an image name without its tag; the ":" of a registry's port is no tag. A container name has no ":".
func dockerRepository(name string) string {
	if i := strings.LastIndexByte(name, ':'); i > strings.LastIndexByte(name, '/') {
		return name[:i]
	}
	return name
}

// dockerCheck accepts exact names only (no options, ids, globs or digests), finds what name is, and says why verb may
// not touch it: running containers on remove, `--rm` running containers with an anonymous volume on stop (notes container
// removal otherwise), ambiguous kinds or duplicate names, non-task volumes/networks, in-use resources (dockerUsed), and
// networks with endpoints (dockerEndpoints). For a volume it records CreatedAt.
func dockerCheck(patterns []string, verb, name string, st dockerState) (dockerTarget, error) {
	var found []dockerTarget
	for _, c := range st.containers {
		if c.name() == name {
			if verb == "remove" && c.State.Running {
				return dockerTarget{}, fmt.Errorf("%s is running: horde docker stop %s first", name, name)
			}
			goes := c.State.Running && c.HostConfig.AutoRemove    // one that never started stays after a stop (probed 2026-12-22)
			if verb == "stop" && goes && c.hasAnonymousVolume() { // a named volume stays
				return dockerTarget{}, fmt.Errorf("%s was started with --rm and has an anonymous volume, which docker would delete for good with the container: an executor stops it", name)
			}
			found = append(found, dockerTarget{kind: "container", name: name, id: c.ID, autoRemove: goes})
		}
	}
	for _, i := range st.images {
		if !i.untagged() && i.name() == name {
			found = append(found, dockerTarget{kind: "image", name: name, id: i.ID})
		}
	}
	for _, v := range st.volumes {
		if v.Name == name {
			found = append(found, dockerTarget{kind: "volume", name: name})
		}
	}
	for _, n := range st.networks {
		if n.Name == name {
			found = append(found, dockerTarget{kind: "network", name: name, id: n.ID})
		}
	}
	switch {
	case len(found) == 0 && verb == "stop":
		return dockerTarget{}, fmt.Errorf("no container %s: stop takes containers only", name)
	case len(found) == 0:
		return dockerTarget{}, fmt.Errorf("no container, image, volume or network %s (an image is given as name:tag)", name)
	case len(found) > 1 && found[0].kind == found[1].kind:
		return dockerTarget{}, fmt.Errorf("several %ss are named %s", found[0].kind, name)
	case len(found) > 1:
		return dockerTarget{}, fmt.Errorf("%s fits several kinds (%s and %s): an executor removes it", name, found[0].kind, found[1].kind)
	}
	t := found[0]
	switch t.kind {
	case "container":
		return t, nil
	case "image":
		if verb == "stop" {
			return t, fmt.Errorf("%s is an image: stop takes containers", name)
		}
	default:
		if !dockerOwn(dockerTaskPatterns(patterns), name) {
			return t, fmt.Errorf("%s is a %s: %s", name, t.kind, dockerTaskRule)
		}
	}
	if err := dockerUsed(patterns, t, st.containers); err != nil {
		return t, err
	}
	switch t.kind {
	case "network":
		return t, dockerEndpoints(t)
	case "volume":
		var err error
		if t.created, err = dockerVolumeCreated(name); err != nil {
			return t, fmt.Errorf("volume %s: %w", name, err)
		}
	}
	return t, nil
}

// dockerVolumeCreated tells a volume from a later one of the same name.
func dockerVolumeCreated(name string) (string, error) {
	text, err := dockerRun(dockerLimit, "volume", "inspect", name)
	if err != nil {
		return "", err
	}
	var got []struct{ CreatedAt string }
	if err := json.Unmarshal([]byte(text), &got); err != nil || len(got) != 1 {
		return "", errors.New("docker volume inspect gave no readable answer")
	}
	return got[0].CreatedAt, nil
}

const dockerTaskRule = "volumes and networks need a pattern that holds the word task- before its first * in the profile key Docker, which horde profile set asks the owner for"

// dockerUsed refuses an image, volume or network that a container uses, a stopped one too.
func dockerUsed(patterns []string, t dockerTarget, containers []dockerContainer) error {
	for _, c := range containers {
		switch {
		case t.kind == "image" && c.Image != t.id, t.kind == "volume" && !c.hasVolume(t.name), t.kind == "network" && !c.onNetwork(dockerNamed{t.id, t.name}):
		case dockerOwn(patterns, c.name()):
			return fmt.Errorf("container %s uses %s %s: remove it first, in a call of its own", c.name(), t.kind, t.name)
		default:
			return fmt.Errorf("a container that is not this project's uses %s %s: leave the %s", t.kind, t.name, t.kind)
		}
	}
	return nil
}

// dockerEndpoints refuses a network something is attached to now, a container or not.
func dockerEndpoints(t dockerTarget) error {
	text, err := dockerRun(dockerLimit, "network", "inspect", t.id)
	if err != nil {
		return fmt.Errorf("network %s: %w", t.name, err)
	}
	var got []struct{ Containers map[string]any }
	if err := json.Unmarshal([]byte(text), &got); err != nil || len(got) != 1 {
		return fmt.Errorf("network %s: docker network inspect gave no readable answer", t.name)
	}
	if len(got[0].Containers) > 0 {
		return fmt.Errorf("network %s has an endpoint: something is still attached to it", t.name)
	}
	return nil
}

// dockerAct acts on the id that was checked, so a name taken over in between redirects nothing, and never with force
// or prune flags (`rmi --no-prune`): docker's own refusal stands. Only a container goes with -v: docker then deletes its
// unnamed volumes that no other container holds and keeps the named ones (probed 2026-12-25). It re-checks
// stopped-container use on networks and image names before removal; an image with other names goes by name, and a volume
// must match its checked CreatedAt.
// Docker's error text (dockerSaid) is withheld on non-container removals because it can name another project's container.
func dockerAct(patterns []string, verb string, t dockerTarget) error {
	var err error
	switch {
	case verb == "stop":
		_, err = dockerRun(dockerStopLimit, "container", "stop", t.id)
	case t.kind == "container":
		_, err = dockerRun(dockerLimit, "container", "rm", "-v", t.id) // its unnamed volumes too (owner, 2026-12-25)
	case t.kind == "volume":
		created, lerr := dockerVolumeCreated(t.name)
		if lerr != nil {
			return lerr
		}
		if created != t.created {
			return errors.New("the volume was made anew after the check")
		}
		_, err = dockerRun(dockerLimit, "volume", "rm", t.name)
	case t.kind == "network":
		// docker removes a network that only stopped containers hold (probed 2026-12-22): ask again just before
		containers, lerr := dockerContainers()
		if lerr != nil {
			return lerr
		}
		if err := dockerUsed(patterns, t, containers); err != nil {
			return err
		}
		_, err = dockerRun(dockerLimit, "network", "rm", t.id)
	default:
		images, lerr := dockerImageNames()
		if lerr != nil {
			return lerr
		}
		if !slices.ContainsFunc(images, func(i dockerImage) bool { return i.name() == t.name && i.ID == t.id }) {
			return errors.New("the name is gone or names another image now")
		}
		ref := t.id
		if slices.ContainsFunc(images, func(i dockerImage) bool { return i.ID == t.id && i.Repository != "<none>" && i.name() != t.name }) {
			ref = t.name
		}
		_, err = dockerRun(dockerLimit, "rmi", "--no-prune", ref)
	}
	var said dockerSaid
	if t.kind != "container" && errors.As(err, &said) { // e.g. "has active endpoints (name:...)": another project's container
		return errors.New("docker refused it, most likely because something uses it by now (docker's text is withheld, it can name other projects); see horde docker list")
	}
	return err
}

// dockerSaid is docker's own error line.
type dockerSaid string

func (s dockerSaid) Error() string { return string(s) }

// dockerList prints this project's containers, tagged images, and task-pattern volumes/networks, counting foreign items
// and untagged images without naming them (untagged images are not covered by horde docker stop/remove).
func dockerList(patterns []string, st dockerState, stdout io.Writer) error {
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	used, own, tagged, untagged := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	others := 0
	fmt.Fprintf(w, "docker: containers of this project (%s)\n", strings.Join(patterns, ", "))
	for _, c := range st.containers {
		if !dockerOwn(patterns, c.name()) {
			others++
			continue
		}
		used[c.Image] = true
		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n", c.name(), c.State.Status, c.Config.Image, dockerAge(time.Since(c.Created)))
	}
	fmt.Fprintln(w, "docker: images of this project")
	for _, i := range st.images {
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
	named := func(kind string, all []dockerNamed) (others int) {
		fmt.Fprintf(w, "docker: %ss of this project\n", kind)
		for _, n := range all {
			if !dockerNameRe.MatchString(n.Name) || !dockerOwn(dockerTaskPatterns(patterns), n.Name) {
				others++
				continue
			}
			use := "not used by a container"
			if dockerUsed(patterns, dockerTarget{kind: kind, name: n.Name, id: n.ID}, st.containers) != nil {
				use = "used by a container"
			}
			fmt.Fprintf(w, "  %s\t%s\n", n.Name, use)
		}
		return others
	}
	volumes, networks := named("volume", st.volumes), named("network", st.networks)
	if len(dockerTaskPatterns(patterns)) == 0 {
		fmt.Fprintln(w, "docker: "+dockerTaskRule)
	}
	count := func(ids map[string]bool, known ...map[string]bool) (n int) {
		for id := range ids {
			if !slices.ContainsFunc(known, func(k map[string]bool) bool { return k[id] }) {
				n++
			}
		}
		return n
	}
	fmt.Fprintf(w, "docker: others, not shown: %d containers, %d images, %d untagged images, %d volumes, %d networks\n",
		others, count(tagged, own), count(untagged, own, tagged), volumes, networks)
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
			return nil, err
		}
	}
	return nil, errors.New("containers kept disappearing while they were read: run it again") // docker's text holds a foreign id
}

// dockerRead reads what verb needs.
func dockerRead(verb string) (st dockerState, err error) {
	if st.containers, err = dockerContainers(); err != nil {
		return st, err
	}
	if st.images, err = dockerImageNames(); err != nil || verb == "stop" {
		return st, err
	}
	if st.volumes, err = dockerVolumeNames(); err != nil {
		return st, err
	}
	st.networks, err = dockerRows(func(n dockerNamed) bool { return n.ID != "" && n.Name != "" }, "network", "ls", "--no-trunc")
	return st, err
}

func dockerVolumeNames() ([]dockerNamed, error) {
	return dockerRows(func(v dockerNamed) bool { return v.Name != "" }, "volume", "ls")
}

// dockerImageNames are the names of all images, one row each, untagged images included (-a: docker 29 hides them).
func dockerImageNames() ([]dockerImage, error) {
	return dockerRows(func(i dockerImage) bool { return i.ID != "" }, "image", "ls", "-a", "--no-trunc")
}

// dockerRows are the rows of a docker listing, one JSON object a line; a row that is not whole is an error.
func dockerRows[R any](whole func(R) bool, args ...string) (out []R, err error) {
	text, err := dockerRun(dockerLimit, append(args, "--format", "json")...)
	if err != nil {
		return nil, err
	}
	for _, l := range strings.Split(text, "\n") {
		if l == "" {
			continue
		}
		var r R
		if err := json.Unmarshal([]byte(l), &r); err != nil || !whole(r) {
			return nil, fmt.Errorf("docker %s %s gave a line that is not its JSON", args[0], args[1])
		}
		out = append(out, r)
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
		why, _, _ = strings.Cut(strings.TrimSpace(string(ee.Stderr)), "\n")
		return "", dockerSaid(why)
	}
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
