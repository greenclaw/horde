// Horde site: the task player, the parallel lanes, the command filter, the copy button. No network.
(function () {
  "use strict";
  var reduce = window.matchMedia("(prefers-reduced-motion: reduce)");
  var $ = function (id) { return document.getElementById(id); };
  var T = ".horde/tasks/FIX-1";

  // ---- one task. Every horde line below is printed by the code at internal/horde or internal/report (paths shortened to the task dir).
  var C = function (v, a) { return { k: "cmd", v: v, a: a || "" }; };
  var L = function (k, t) { return { k: k, t: t }; };
  var STAGES = [
    { name: "Brief", tag: "brief.md", who: "lead", at: "lead", title: "The lead writes the brief",
      caption: "The brief is a file in the main checkout: the objective, the decisions already made, the scope, the commands that prove the task is done, and who owns each stage. The executor gets nothing else.",
      lines: [L("note", "# " + T + "/brief.md"), L("file", "# Task FIX-1: an empty config file crashes myapp"), L("file", "## Run config"),
        L("file", "Mode: session"), L("file", "## Stage owners"), L("file", "## Objective"),
        L("file", "## Decisions already made (do not revisit; if one is wrong, stop and report)"), L("file", "## Scope"),
        L("file", "## Done when"), L("file", "- `go vet ./...` passes"), L("file", "- `go test ./...` passes"), L("file", "## If blocked")] },
    { name: "Launch", tag: "horde launch", who: "lead", at: "lead", title: "horde launch starts the executor",
      caption: "Horde checks the brief, creates the task branch at the brief's base and starts a Claude Code session in its own worktree. The launch message carries only the task id and the brief's path.",
      lines: [C("horde launch", " " + T + " --harness claude"), L("good", "launch: ok (claude on opus, effort medium)"),
        L("note", "# the executor's first message:"), L("out", "Task FIX-1: implement. Brief: " + T + "/brief.md")] },
    { name: "Work", tag: "own worktree", who: "executor", at: "executor", title: "The executor works in its worktree",
      caption: "It implements the change, runs the checks the brief lists, commits to its own branch and writes report.json. A post-tool hook records every command it runs, with its exit code. It never pushes or merges.",
      lines: [C("horde report new", " " + T), L("out", "created " + T + "/report.json"),
        L("note", "# implements, commits to its own branch, fills the report"), L("note", "# then claims it is done")] },
    { name: "Stop hook refusal", tag: "stop hook", who: "stop hook", at: "executor", bad: true, title: "The stop hook refuses the claim",
      caption: "The Claude Code stop hook compares the report with the session's ledger of commands. The brief says go test ./... must pass, and it never ran after the last change, so the stop is refused and the refusal says what to run. After three identical refusals the hook lets the session stop, records that it gave up, and that claim is not accepted; a later claim whose checks pass is.",
      lines: [L("bad", "Stop refused: " + T + "/report.json is missing or invalid."),
        L("bad", "- done_when[1] \"go test ./...\": never ran in the recorded session; run it as its own command after your last change"),
        L("out", "`horde report new " + T + "` creates the skeleton; fill it, run each Done-when command as its own command without a pipe after your last change, then re-check with `horde report check " + T + " --session <id> --fresh <worktree>` before you finish.")] },
    { name: "Rerun", tag: "checks pass", who: "executor", at: "executor", title: "It runs the check and claims again",
      caption: "go test ./... runs as its own command, not piped, and the ledger records its exit 0. On the next claim the stop hook finds a valid report and a passing run after the last change, and lets the session stop.",
      lines: [C("go test", " ./..."), C("horde report check", " " + T), L("out", "ok"), L("note", "# claims again: accepted, the stop hook lets it stop")] },
    { name: "Gate", tag: "horde gate", who: "lead", at: "lead", title: "horde gate: risk list, then reviewers",
      caption: "The gate repeats the acceptance, sends the executor a risk list from a read-only agent and waits for its answers. The next run starts one fresh headless reviewer per review kind the brief names, on the accepted head.",
      lines: [C("horde gate", " " + T), L("out", "ok, status: success"), L("out", "gate: phase risk list, head 3f9c2a1"),
        L("out", "risk list: sent"), L("out", "gate: risk list sent"), L("note", "# the executor answers the risk list"),
        C("horde gate", " " + T), L("out", "ok, status: success"), L("out", "gate: phase review, head 3f9c2a1")] },
    { name: "Fix round", tag: "fix-round-1.md", who: "gate", at: "lead", bad: true, title: "A finding becomes a fix round",
      caption: "Every reviewer finding goes back to the same executor in fix-round-1.md. The executor fixes it, reruns its checks and claims again, and the stop hook checks that claim too. A third round needs the lead's written decision.",
      lines: [L("bad", "gate: fix round 1 sent (1 findings)"), L("note", "# fix-round-1.md, as the executor reads it:"), L("file", "## reviewer"),
        L("file", "- [review] F1 | important | internal/config/load.go:42 | an empty file returns a nil config without an error"),
        L("note", "# the executor fixes it, reruns go test ./..., claims again")] },
    { name: "Clean", tag: "gate: clean", who: "lead", at: "lead", good: true, title: "The next review comes back clean",
      caption: "After the new claim only the change is reviewed. No findings: the gate records the review on the accepted head and hands the task back to the lead.",
      lines: [C("horde gate", " " + T), L("out", "ok, status: success"), L("out", "gate: phase review, head 7d41e0b"),
        L("good", "gate: clean, ready for the lead's ship")] },
    { name: "Ship", tag: "horde ship", who: "lead", at: "lead", good: true, title: "horde ship merges, then cleans up",
      caption: "Ship pushes the branch, opens the pull request and runs the project's ship command. It refuses work without acceptance, without the reviews the brief names, or with a head past the accepted commit. Then it removes the session and the worktree from a clean tree, and deletes the branch only once the merge is proven.",
      lines: [C("horde ship", " " + T), L("out", "pull request pr:#42"), L("out", "cleanup: removed agent-deck session 4be1c0de"),
        L("out", "cleanup: removed worktree .worktrees/feature-task-FIX-1"), L("out", "cleanup: deleted branch feature/task/FIX-1 (was 7d41e0b)"),
        L("out", "done: ok"), L("good", "DONE")] }
  ];

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }
  function lineNode(l) {
    var s = el("span", "ln " + l.k);
    if (l.k === "cmd") {
      s.appendChild(el("span", "p", "$ "));
      s.appendChild(el("b", null, l.v));
      s.appendChild(el("span", null, l.a));
    } else s.textContent = l.t;
    return s;
  }

  // ---- player
  var list = $("stage-list"), term = $("term"), playBtn = $("play"), fill = $("progress-fill");
  var cur = 0, playing = false, timer = 0, t0 = 0, raf = 0;
  var buttons = STAGES.map(function (s, i) {
    var li = el("li"), b = el("button");
    b.type = "button";
    b.appendChild(el("span", s.bad ? "k-bad" : null, s.name));
    b.appendChild(el("span", "tag", s.tag));
    b.addEventListener("click", function () { pause(); show(i, true); });
    li.appendChild(b); list.appendChild(li);
    return b;
  });
  function dur(i) { return 3200 + STAGES[i].lines.length * 420; }
  function show(i, announce) {
    cur = i;
    var s = STAGES[i];
    buttons.forEach(function (b, k) {
      if (k === i) b.setAttribute("aria-current", "step"); else b.removeAttribute("aria-current");
      b.classList.toggle("seen", k < i);
    });
    var who = $("stage-who");
    who.textContent = s.who;
    who.className = "who" + (s.bad ? " bad" : "");
    $("stage-title").textContent = s.title;
    $("stage-caption").textContent = s.caption;
    $("stage-pos").textContent = "stage " + (i + 1) + " of " + STAGES.length;
    term.textContent = "";
    for (var k = 0; k <= i; k++) {
      var lines = STAGES[k].lines;
      if (k === 0 || STAGES[k].at !== STAGES[k - 1].at) lines = [L("sep", "--- " + STAGES[k].at + " session ---")].concat(lines);
      lines.forEach(function (l, n) {
        var node = lineNode(l);
        if (k < i) node.classList.add("old");
        else { node.classList.add("new"); node.style.animationDelay = (n * 90) + "ms"; }
        term.appendChild(node);
      });
    }
    term.scrollTop = term.scrollHeight;
    $("term-title").textContent = s.at + " session: myapp, task FIX-1";
    if (list.scrollWidth > list.clientWidth) { // the phone layout scrolls the stage list sideways: keep the current one in view
      var lr = list.getBoundingClientRect(), br = buttons[i].getBoundingClientRect();
      list.scrollTo({ left: list.scrollLeft + br.left + br.width / 2 - (lr.left + lr.width / 2), behavior: reduce.matches ? "auto" : "smooth" });
    }
    var pct = (i / (STAGES.length - 1)) * 100;
    $("rail-fill").style.width = pct + "%";
    var tok = $("rail-token");
    tok.style.left = pct + "%";
    tok.className = "token" + (s.bad ? " bad" : s.good ? " good" : "");
    if (announce) $("stage-live").textContent = "Stage " + (i + 1) + " of " + STAGES.length + ": " + s.title;
    fill.style.width = "0";
    if (playing) schedule();
  }
  function schedule() {
    clearTimeout(timer); cancelAnimationFrame(raf);
    t0 = performance.now();
    var d = dur(cur);
    var tick = function (now) {
      fill.style.width = Math.min(100, (now - t0) / d * 100) + "%";
      if (playing) raf = requestAnimationFrame(tick);
    };
    raf = requestAnimationFrame(tick);
    timer = setTimeout(function () { show((cur + 1) % STAGES.length); }, d);
  }
  function play() {
    playing = true;
    playBtn.classList.add("on"); playBtn.setAttribute("aria-label", "Pause");
    schedule();
  }
  function pause() {
    playing = false;
    clearTimeout(timer); cancelAnimationFrame(raf);
    playBtn.classList.remove("on"); playBtn.setAttribute("aria-label", "Play");
  }
  playBtn.addEventListener("click", function () { playing ? pause() : play(); });
  $("prev").addEventListener("click", function () { pause(); show((cur + STAGES.length - 1) % STAGES.length, true); });
  $("next").addEventListener("click", function () { pause(); show((cur + 1) % STAGES.length, true); });
  list.addEventListener("keydown", function (e) {
    var k = buttons.indexOf(document.activeElement);
    if (k < 0) return;
    var to = { ArrowDown: k + 1, ArrowRight: k + 1, ArrowUp: k - 1, ArrowLeft: k - 1, Home: 0, End: STAGES.length - 1 }[e.key];
    if (to == null) return;
    e.preventDefault();
    buttons[(to + STAGES.length) % STAGES.length].focus();
  });
  show(0);

  // ---- many at once: each lane walks its own script; the first frame shows the five states side by side
  var STEP = { // stage index on the 9-stage track, state, the lane's last line
    work: [2, "working", function (id) { return "Task " + id + ": implement. Brief: .horde/tasks/" + id + "/brief.md"; }],
    report: [2, "working", function (id) { return "created .horde/tasks/" + id + "/report.json"; }],
    refused: [3, "refused", function (id) { return "Stop refused: .horde/tasks/" + id + "/report.json is missing or invalid."; }],
    rerun: [4, "working", function () { return "ok"; }],
    risk: [5, "working", function () { return "gate: risk list sent"; }],
    fix: [6, "fix", function () { return "gate: fix round 1 sent (2 findings)"; }],
    wait: [6, "fix", function () { return "gate: waiting for the fix round"; }],
    clean: [7, "clean", function () { return "gate: clean, ready for the lead's ship"; }],
    shipped: [8, "shipped", function () { return "DONE"; }]
  };
  var LABEL = { working: "working", refused: "refused", fix: "fix round", clean: "clean", shipped: "shipped" };
  var LANES = [
    { id: "FIX-2", path: ["work", "report", "refused", "rerun", "risk", "clean", "shipped"], at: 1 },
    { id: "FIX-3", path: ["work", "report", "refused", "rerun", "risk", "fix", "wait", "clean", "shipped"], at: 2 },
    { id: "DOCS-1", path: ["work", "report", "rerun", "risk", "fix", "wait", "clean", "shipped"], at: 4 },
    { id: "API-4", path: ["work", "report", "rerun", "risk", "clean", "shipped"], at: 4 },
    { id: "TEST-1", path: ["work", "report", "refused", "rerun", "risk", "fix", "wait", "clean", "shipped"], at: 8 }
  ];
  var fleet = $("fleet");
  LANES.forEach(function (ln) {
    var li = el("li", "lane"), id = el("p", "id", ln.id);
    id.style.margin = "0";
    id.appendChild(el("span", "branch", "feature/task/" + ln.id));
    ln.badge = el("span", "badge");
    ln.track = el("div", "track");
    ln.track.setAttribute("aria-hidden", "true");
    for (var i = 0; i < 9; i++) ln.track.appendChild(el("i"));
    ln.last = el("p", "last");
    li.appendChild(id); li.appendChild(ln.badge); li.appendChild(ln.track); li.appendChild(ln.last);
    fleet.appendChild(li);
    ln.li = li;
    drawLane(ln, false);
  });
  function drawLane(ln, flash) {
    var st = STEP[ln.path[ln.at]], state = st[1];
    ln.badge.className = "badge " + state;
    ln.badge.textContent = LABEL[state];
    Array.prototype.forEach.call(ln.track.children, function (c, i) {
      c.className = i < st[0] ? "on" : i === st[0] ? "at" : "";
    });
    ln.last.textContent = st[2](ln.id);
    ln.last.className = "last" + (state === "refused" || state === "fix" ? " bad" : state === "clean" || state === "shipped" ? " good" : "");
    if (flash) { ln.li.classList.remove("flash"); void ln.li.offsetWidth; ln.li.classList.add("flash"); }
  }
  var fleetTimer = 0, fleetOn = false, fleetTick = 0, fleetBtn = $("fleet-toggle");
  function fleetStep() {
    fleetTick++;
    LANES.forEach(function (ln, k) {
      if ((fleetTick + k) % 2) return; // lanes move at different moments
      ln.at = (ln.at + 1) % ln.path.length;
      drawLane(ln, true);
    });
  }
  function fleetSet(on) {
    fleetOn = on;
    clearInterval(fleetTimer);
    if (on) fleetTimer = setInterval(fleetStep, 1300);
    fleetBtn.textContent = on ? "Pause" : "Play"; // the label names the action, so no aria-pressed
    fleetBtn.setAttribute("aria-label", on ? "Pause the executors" : "Play the executors");
  }
  fleetBtn.addEventListener("click", function () { userFleet = true; fleetSet(!fleetOn); });
  var userFleet = false, userPlayer = false;
  playBtn.addEventListener("click", function () { userPlayer = true; });
  ["prev", "next"].forEach(function (id) { $(id).addEventListener("click", function () { userPlayer = true; }); });
  list.addEventListener("click", function () { userPlayer = true; });
  fleetSet(false);

  // auto-play while visible, never under reduced motion; a user's choice is kept
  if ("IntersectionObserver" in window) {
    var io = new IntersectionObserver(function (entries) {
      entries.forEach(function (en) {
        if (reduce.matches) return;
        if (en.target.id === "player" && !userPlayer) { if (en.isIntersecting) { if (!playing) play(); } else if (playing) pause(); }
        if (en.target.id === "fleet" && !userFleet) fleetSet(en.isIntersecting);
      });
    }, { threshold: 0.35 });
    io.observe($("player")); io.observe(fleet);
  } else if (!reduce.matches) { play(); fleetSet(true); }
  reduce.addEventListener && reduce.addEventListener("change", function () { if (reduce.matches) { pause(); fleetSet(false); } });

  // ---- commands, from `horde --help`; grouped as in the README
  var CMDS = [
    ["Set up", "horde install [--dir <bin-dir>] [--claude-dir <claude-dir>] [--print-only]", "installs the binary and the delegate skill, writes the hooks into the Claude Code user settings"],
    ["Set up", "horde init [dir] | --all", "installs or updates .horde/ in a repository; --all updates every repository initialised before"],
    ["Launch", "horde launch <task dir> --harness claude|kimi|agy [--model m] [--effort e]", "starts the executor session from the brief, in its own worktree"],
    ["Launch", "horde adopt <task dir> <session id or title>", "makes a fresh Claude session you started the executor; refuses an incomplete brief or a task that already has an executor"],
    ["Watch", "horde status <task dir>", "session state, last output, commits, report check, fix rounds"],
    ["Watch", "horde tasks [--all] [--lead <title>] [dir]", "unfinished tasks, one line each; --lead keeps one lead's tasks"],
    ["Watch", "horde send <task dir> <file> | --pause <task dir>", "sends the executor a fix round or a message; prints its status first; a fix round is refused once if it committed since your last look (--anyway sends it)"],
    ["Watch", "horde model <task dir> opus|sonnet|haiku|<agy model id> [reason...]", "switches a running Claude or Antigravity executor's model"],
    ["Accept", "horde report new|put|check <task> ...", "report skeleton, hand-in, validation; check --accept is the lead's acceptance"],
    ["Accept", "horde gate [--reviewer-model sonnet|opus] <task dir> | --risk-delivered <task dir>", "acceptance, risk list, reviewers, fix rounds"],
    ["Accept", "horde review <task dir> <kind> <file>", "records a review the lead ran itself"],
    ["Accept", "horde critique <task dir> <pgate-agy result.json | wf_ run id> [--stats <file>]", "records the plan critique a brief claims"],
    ["Ship", "horde ship [--keep] <task> [<pr>]", "pushes, opens the PR, runs the ship command, cleans up what it can prove merged; --keep skips the cleanup"],
    ["Ship", "horde ship [--keep] --tasks <task> <task>... [<pr> --review <file> --head <sha>]", "merges several accepted tasks into one integration PR, or ships that PR"],
    ["Ship", "horde ship --no-task <pr>", "runs the ship command for a pull request without a task"],
    ["Ship", "horde done [--into <branch>] <task dir>", "removes a merged task's session, worktree and branch"],
    ["Ship", "horde close <task dir> <reason...>", "ends a task that will not ship"],
    ["Improve", "horde feedback <text...> | - | --file <file> | list [--all] | show <id>", "records a problem with Horde itself, lists or shows the notes"],
    ["Improve", "horde remind <YYYY-MM-DD> <text...> | list [--all]", "a dated check, offered when due"],
    ["Improve", "horde watch [--plist] --repo <main checkout> | --seed", "one tick: delivers feedback, reminders and executor notices to live leads"],
    ["Improve", "horde take <id> | --hold <id> | --done <id> | --release <id>", "claims a delivered notice, finishes it or gives it up"],
    ["Improve", "horde digest [--side work|personal] [--since T] [--until T] [--all] [--json] [--prompt]", "recurring problems and fix-round statistics from past sessions"],
    ["Improve", "horde digest --triage | --plist", "a daily triage run on the digest, or the LaunchAgent that runs it"],
    ["Other", "horde dispatcher [--name <part>] [--on|--off|--settings-only] [dir] [-- agent-deck launch flags]", "launches an experimental coordinator that cannot write product code; --name starts one more, for a part of the repository"],
    ["Other", "horde version", "the commit the binary was built from"],
    ["Other", "horde hook pre-tool|post-tool|stop|session-start", "called by Claude Code hooks, not by you"]
  ];
  var groups = $("cmd-groups"), input = $("cmd-filter"), count = $("cmd-count");
  function mark(parent, text, q) {
    if (!q) { parent.appendChild(document.createTextNode(text)); return; }
    var lo = text.toLowerCase(), i = 0, j;
    while ((j = lo.indexOf(q, i)) >= 0) {
      parent.appendChild(document.createTextNode(text.slice(i, j)));
      parent.appendChild(el("mark", null, text.slice(j, j + q.length)));
      i = j + q.length;
    }
    parent.appendChild(document.createTextNode(text.slice(i)));
  }
  function render() {
    var q = input.value.trim().toLowerCase(), n = 0, by = {};
    groups.textContent = "";
    CMDS.forEach(function (c) {
      if (q && (c[0] + " " + c[1] + " " + c[2]).toLowerCase().indexOf(q) < 0) return;
      (by[c[0]] = by[c[0]] || []).push(c); n++;
    });
    Object.keys(by).forEach(function (g) {
      var box = el("div", "cmd-group"), dl = el("dl");
      box.setAttribute("role", "group"); box.setAttribute("aria-label", g);
      box.appendChild(el("h3", null, g));
      by[g].forEach(function (c) {
        var row = el("div", "row"), dt = el("dt"), dd = el("dd");
        mark(dt, c[1], q); mark(dd, c[2], q);
        row.appendChild(dt); row.appendChild(dd); dl.appendChild(row);
      });
      box.appendChild(dl); groups.appendChild(box);
    });
    if (!n) groups.appendChild(el("p", "empty", "No command matches \u201c" + input.value.trim() + "\u201d. Try gate, ship or report."));
    count.textContent = n === CMDS.length ? n + " commands" : n + " of " + CMDS.length + " commands";
  }
  input.addEventListener("input", render);
  input.addEventListener("keydown", function (e) { if (e.key === "Escape") { input.value = ""; render(); } });
  render();

  // ---- copy the install commands
  document.querySelectorAll("button[data-copy]").forEach(function (b) {
    var status = b.closest(".install").querySelector(".copy-status"), label = b.querySelector(".copy-label");
    b.addEventListener("click", function () {
      var pre = $(b.getAttribute("data-copy"));
      var text = pre.textContent.split("\n").map(function (s) { return s.replace(/^\$ /, ""); }).join("\n");
      var ok = function () {
        label.textContent = "copied"; b.classList.add("done"); status.textContent = "Copied the four install commands.";
        setTimeout(function () { label.textContent = "copy"; b.classList.remove("done"); status.textContent = ""; }, 2400);
      };
      var fallback = function () {
        var ta = el("textarea"); ta.value = text; ta.setAttribute("readonly", ""); ta.style.position = "fixed"; ta.style.opacity = "0";
        document.body.appendChild(ta); ta.select();
        var done = false;
        try { done = document.execCommand("copy"); } catch (e) { done = false; }
        document.body.removeChild(ta); b.focus();
        if (done) ok(); else status.textContent = "Copy is blocked here: select the commands and press Ctrl+C or Cmd+C.";
      };
      if (navigator.clipboard && window.isSecureContext) navigator.clipboard.writeText(text).then(ok, fallback);
      else fallback();
    });
  });
})();
