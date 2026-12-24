package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// writeCI writes the workflow ci.yml of the repository in dir.
func writeCI(t *testing.T, dir, body string) {
	t.Helper()
	wf := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wf, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(wf, "ci.yml"), body)
}

// ciTests derives the Tests check of a repository whose only workflow is ci.yml with this body.
func ciTests(t *testing.T, body string) ciCheck {
	t.Helper()
	dir := t.TempDir()
	writeCI(t, dir, body)
	tests, _ := deriveCIChecks(dir)
	return tests
}

// A form the hand-written reader does not fully understand leaves the step out by name; it never becomes a command that
// differs from what CI runs (2026-12-24).
func TestDeriveCILeavesOutWhatItCannotRead(t *testing.T) {
	const job = "jobs:\n  test:\n    runs-on: ubuntu-latest\n"
	const steps = job + "    steps:\n"
	const good = "      - run: go test ./...\n"
	const rm = `rm -rf "$OUT"/* && pytest`
	cases := []struct {
		name, body string
		cmd        string // the whole derived command
		omitted    string // what the reason names, "" for no left-out step
	}{
		// N1: variables only CI sets
		{"job env", job + "    env: {OUT: build}\n    steps:\n      - run: " + rm + "\n" + good, "go test ./...", "step 1 (env)"},
		{"job env block", job + "    env:\n      OUT: build\n    steps:\n      - run: " + rm + "\n" + good, "go test ./...", "step 1 (env)"},
		{"job env after steps", steps + "      - run: " + rm + "\n" + good + "    env:\n      OUT: build\n", "go test ./...", "step 1 (env)"},
		{"job env alias", job + "    env: *e\n    steps:\n      - run: " + rm + "\n" + good, "go test ./...", "step 1 (env)"},
		{"workflow env", "env:\n  OUT: build\n" + steps + "      - run: " + rm + "\n" + good, "go test ./...", "step 1 (env)"},
		{"workflow env at the end", steps + "      - run: " + rm + "\n" + good + "env: {OUT: build}\n", "go test ./...", "step 1 (env)"},
		{"container", job + "    container:\n      image: x\n      env:\n        OUT: build\n    steps:\n      - run: " + rm + "\n" + good, "go test ./...", "step 1 (env)"},
		{"env set through GITHUB_ENV", steps + "      - run: |\n          a=1\n          echo OUT=build >> \"$GITHUB_ENV\"\n      - run: " + rm + "\n" + good, "go test ./...", "step 1 (multi-line), step 2 (env)"},
		{"env, nested shell", job + "    env: {OUT: build}\n    steps:\n      - run: bash -c 'rm -rf \"$OUT\"/*'\n" + good, "go test ./...", "step 1 (env)"},
		{"env, nested shell with grouped flags", job + "    env: {OUT: build}\n    steps:\n      - run: sh -ce 'rm -rf \"$OUT\"/*'\n      - run: bash -cx 'rm -rf \"$OUT\"/*'\n" + good, "go test ./...", "step 1 (env), step 2 (env)"},
		{"env, nested shell after other options", job + "    env: {OUT: build}\n    steps:\n      - run: /bin/bash -e -o pipefail -c 'rm -rf \"$OUT\"/*'\n      - run: sh -c \"rm -rf \\$OUT/*\"\n" + good, "go test ./...", "step 1 (env), step 2 (env)"},
		{"env, any program with a script of its own", job + "    env: {OUT: build}\n    steps:\n      - run: npx -c 'rm -rf \"$OUT\"/*'\n      - run: echo x|sh -c 'rm -rf \"$OUT\"/*'\n" + good, "go test ./...", "step 1 (env), step 2 (env)"},
		{"env, a flag with a c is no nested shell", job + "    env: {OUT: build}\n    steps:\n      - run: go test -race -count=1 -run '^TestUnit$' ./...\n      - run: bash run.sh -race '^X$'\n", "go test -race -count=1 -run '^TestUnit$' ./... && bash run.sh -race '^X$'", ""},
		{"env, no variable read", job + "    env: {OUT: build}\n    steps:\n      - run: awk '{print $1}' f\n      - run: echo \\$5\n" + good, "awk '{print $1}' f && echo \\$5 && go test ./...", ""},
		{"empty env", job + "    env: {}\n    steps:\n      - run: test -z \"$(gofmt -l .)\"\n", `test -z "$(gofmt -l .)"`, ""},
		{"no env", steps + "      - run: test -z \"$(gofmt -l .)\"\n", `test -z "$(gofmt -l .)"`, ""},
		{"runner variables without a dollar sign", steps + "      - run: echo $((GITHUB_RUN_NUMBER+1))\n      - run: printenv RUNNER_TEMP\n" + good, "go test ./...", "step 1 (CI variable), step 2 (CI variable)"},
		{"job env with a tab", job + "    env:\n      \tOUT: build\n    steps:\n      - run: " + rm + "\n" + good, "go test ./...", "step 1 (env)"},
		{"workflow env with a tab", "env:\n\tOUT: build\n" + steps + "      - run: " + rm + "\n" + good, "go test ./...", "step 1 (env)"},
		{"runner variables", steps + "      - run: ls $GITHUB_WORKSPACE\n      - run: ls \"${RUNNER_TEMP}\"\n" + good, "go test ./...", "step 1 (CI variable), step 2 (CI variable)"},

		// N2: steps in a form that is not a block mapping
		{"flow step", steps + "      - { name: sec, run: gosec ./... }\n" + good, "go test ./...", "step 1 (unread YAML)"},
		{"alias step", steps + "      - *step\n" + good, "go test ./...", "step 1 (unread YAML)"},
		{"anchored step", steps + "      - &step\n        run: gosec ./...\n" + good, "go test ./...", "step 1 (unread YAML)"},
		{"flow step on the next line", steps + "      -\n        {run: gosec ./...}\n" + good, "go test ./...", "step 1 (unread YAML)"},
		{"merge key", steps + "      - <<: *step\n        run: gosec ./...\n" + good, "go test ./...", "step 1 (unread YAML)"},
		{"tab after the dash", steps + good + "      -\trun: gosec ./...\n", "go test ./...", "step 2 (unread YAML)"},
		{"flow list of steps", job + "    steps: [{run: gosec ./...}]\n", "", "every step (unread YAML)"},
		{"flow list of steps on the next line", steps + "      [{run: gosec ./...}]\n", "", "every step (unread YAML)"},
		{"alias of steps", job + "    steps: *steps\n", "", "every step (unread YAML)"},
		{"alias of a job", "jobs:\n  test: *job\n", "", "every step (unread YAML)"},
		{"flow jobs", "jobs: {test: {steps: [{run: gosec ./...}]}}\n", "", "jobs (unread YAML)"},
		{"flow jobs on the next line", "jobs:\n  {test: {steps: [{run: gosec ./...}]}}\n", "", "jobs (unread YAML)"},
		{"alias of the jobs", "jobs: *all\n", "", "jobs (unread YAML)"},
		{"merge key in the jobs", "jobs:\n  <<: *all\n  test:\n    steps:\n" + good, "go test ./...", "jobs (unread YAML)"},
		{"JSON file", "{\n  \"jobs\": {\n    \"test\": {\"steps\": [{\"run\": \"gosec ./...\"}]}\n  }\n}\n", "", "jobs (unread YAML)"},
		{"no jobs", "jobs: {}\n", "", ""},
		{"merge key in the job", job + "    <<: *job\n    steps:\n" + good, "", "every step (unread YAML)"},
		{"flow job on the next line", "jobs:\n  test:\n    {steps: [{run: gosec ./...}]}\n", "", "every step (unread YAML)"},
		{"list at the key's indent before steps", job + "    needs:\n    - build\n    steps:\n" + good, "go test ./...", ""},
		{"list at the key's indent after steps", steps + good + "    needs:\n    - build\n    - a: b\n", "go test ./...", ""},
		{"closing bracket at the key's indent", job + "    needs: [\n      a,\n    ]\n    steps:\n" + good, "go test ./...", ""},

		// N3: defaults that say where or how the steps run
		{"flow defaults", "defaults: {run: {working-directory: sub}}\n" + steps + good, "", "every step (unread YAML)"},
		{"flow defaults.run", "defaults:\n  run: {working-directory: sub}\n" + steps + good, "", "every step (unread YAML)"},
		{"flow defaults of the job", job + "    defaults: {run: {working-directory: sub}}\n    steps:\n" + good, "", "every step (unread YAML)"},
		{"flow defaults.run of the job", job + "    defaults:\n      run: {working-directory: sub}\n    steps:\n" + good, "", "every step (unread YAML)"},
		{"alias in defaults", job + "    defaults:\n      run:\n        working-directory: *dir\n    steps:\n" + good, "", "every step (unread YAML)"},
		{"alias under defaults.run", job + "    defaults:\n      run:\n        *run\n    steps:\n" + good, "", "every step (unread YAML)"},
		{"block defaults", job + "    defaults:\n      run:\n        shell: bash\n    steps:\n" + good, "go test ./...", ""},
		{"empty defaults", "defaults: {}\n" + steps + good, "go test ./...", ""},

		// N4: a value that is not plain text
		{"alias run", steps + "      - run: *lint\n" + good, "go test ./...", "step 1 (unread YAML)"},
		{"tagged run", steps + "      - run: !!str gosec ./...\n" + good, "go test ./...", "step 1 (unread YAML)"},
		{"alias run on the next line", steps + "      - run:\n          *lint\n" + good, "go test ./...", "step 1 (multi-line)"},
		{"alias continue-on-error", steps + "      - run: gosec ./...\n        continue-on-error: *soft\n" + good, "go test ./...", "step 1 (continue-on-error)"},
		{"multi-line working-directory", steps + "      - run: gosec ./...\n        working-directory: a\n          b\n" + good, "go test ./...", "step 1 (unread YAML)"},
		{"alias runner", "jobs:\n  test:\n    runs-on: *win\n    steps:\n" + good, "", "step 1 (shell)"},
		{"unknown escape", steps + "      - run: \"echo \\e[0m\"\n" + good, "go test ./...", "step 1 (multi-line)"},

		// N5: a folded block with a comment line
		{"folded with a comment first", steps + "      - run: >\n          # off for now\n          gosec ./...\n" + good, "go test ./...", "step 1 (multi-line)"},
		{"folded with a comment last", steps + "      - run: >-\n          gosec\n          # ./...\n" + good, "go test ./...", "step 1 (multi-line)"},
		{"folded", steps + "      - run: >-\n          go test\n          ./...\n", "go test ./...", ""},

		// N6: a value cut before its end
		{"plain after a blank line", steps + "      - run: gosec\n\n          ./...\n" + good, "go test ./...", "step 1 (multi-line)"},
		{"plain on the next lines after a blank", steps + "      - run:\n\n          gosec\n          ./...\n" + good, "go test ./...", "step 1 (multi-line)"},
		{"plain with a tab line", steps + "      - run: gosec\n          \t./...\n" + good, "go test ./...", "step 1 (multi-line)"},
		{"block with a tab line", steps + "      - run: |\n          gosec\n          \t./...\n" + good, "go test ./...", "step 1 (multi-line)"},
		{"blank line after a plain value", steps + "      - run: go vet ./...\n\n" + good, "go vet ./... && go test ./...", ""},

		// N7: shell text that does not end where the step ends
		{"open double quote", steps + "      - run: echo \"a\n" + good, "go test ./...", "step 1 (unclosed)"},
		{"open single quote", steps + "      - run: echo it's\n" + good, "go test ./...", "step 1 (unclosed)"},
		{"open parenthesis", steps + "      - run: (cd a && ls\n" + good, "go test ./...", "step 1 (unclosed)"},
		{"stray parenthesis", steps + "      - run: ls )\n" + good, "go test ./...", "step 1 (unclosed)"},
		{"open backtick", steps + "      - run: echo `ls\n" + good, "go test ./...", "step 1 (unclosed)"},
		{"trailing backslash", steps + "      - run: ls \\\n" + good, "go test ./...", "step 1 (unclosed)"},
		{"comment closes the parenthesis", steps + "      - run: |\n          test -z $(ls # x)\n" + good, "go test ./...", "step 1 (comment)"},
		{"open substitution in double quotes", steps + "      - run: echo \"$(ls\"\n" + good, "go test ./...", "step 1 (unclosed)"},
		{"open expansion", steps + "      - run: echo ${X\n" + good, "go test ./...", "step 1 (unclosed)"},
		{"open expansion in double quotes", steps + "      - run: echo \"${X\"\n" + good, "go test ./...", "step 1 (unclosed)"},
		{"closed nested quotes", steps + "      - run: test -z \"$(git ls-files \"*.x\" ${X:-a})\"\n", `test -z "$(git ls-files "*.x" ${X:-a})"`, ""},
		{"ANSI-C quote", steps + "      - run: echo $'it\\'s' && ls\n" + good, "go test ./...", "step 1 (ANSI-C quote)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ciTests(t, tc.body)
			if got.cmd != tc.cmd {
				t.Errorf("command = %q, want %q", got.cmd, tc.cmd)
			}
			_, named, _ := strings.Cut(got.why+got.omitted, "omitted: ")
			if named != tc.omitted {
				t.Errorf("left out = %q, want %q", named, tc.omitted)
			}
		})
	}
}

// A job whose only step is left out gives way to a job of the same rank with a usable command.
func TestDeriveCILeftOutStepDoesNotWin(t *testing.T) {
	got := ciTests(t, "jobs:\n  test-a:\n    steps:\n      - { run: gosec ./... }\n  test-b:\n    steps:\n      - run: go test ./...\n")
	if got.cmd != "go test ./..." || !strings.HasSuffix(got.why, "job test-b") {
		t.Errorf("got %+v, want the command of test-b", got)
	}
}

// A Tests or Lint line taken from CI is text of the repository that agents will run, so init asks to confirm it.
func TestInitConfirmLineNamesChecksFromCI(t *testing.T) {
	const base = "confirm the derived lines Setup, Smoke skill or command, Ship command and Reviewer standard of "
	for _, tc := range []struct{ name, body, want string }{
		{"both", "jobs:\n  test:\n    steps:\n      - run: go test ./...\n  lint:\n    steps:\n      - run: go vet ./...\n", "confirm the derived lines Tests, Lint, Setup, Smoke skill or command, Ship command and Reviewer standard of "},
		{"tests only", "jobs:\n  test:\n    steps:\n      - run: go test ./...\n", "confirm the derived lines Tests, Setup, Smoke skill or command, Ship command and Reviewer standard of "},
		{"nothing usable in CI", "jobs:\n  test:\n    steps:\n      - run: *x\n", base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mainDir, _ := testkit.Repo(t)
			writeCI(t, mainDir, tc.body)
			actions, err := initRepo(mainDir)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(actions, "\n"); !strings.Contains(got, tc.want) {
				t.Errorf("actions = %q, want %q", got, tc.want)
			}
			for _, k := range []string{"Tests", "Lint"} {
				var out, errb strings.Builder
				if code := run([]string{"profile", "set", k, "make check", "--dir", mainDir}, &out, &errb); code != 0 {
					t.Errorf("profile set %s: exit %d: %s%s", k, code, out.String(), errb.String())
				}
			}
		})
	}
}

// "&>" is bash: dash reads "make a &> log" as "make a &" and an empty redirection, so a failure of make is lost.
func TestDeriveLeavesOutBackgroundSteps(t *testing.T) {
	for cmd, want := range map[string]string{
		"make a &> log": "compound shell", "make a &>> log": "compound shell", "make a&>log": "compound shell", "&> log make a": "compound shell",
		"make a &": "compound shell", "make a & make b": "compound shell", "(make a &)": "compound shell", "(make a &> log)": "compound shell",
		"make a > log 2>&1": "", "make a 2>&1 | tee log": "", "(cd x && make a) 2>&1": "", "make a && make b": "",
		"echo 'a & b' \"c &> d\"": "", "echo a \\& b": "",
	} {
		if got := shellStepIssue(cmd); got != want {
			t.Errorf("%s: %q, want %q", cmd, got, want)
		}
	}
}
