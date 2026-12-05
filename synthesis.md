# Harness orchestration: synthesis

Research question: how do current agent harnesses organise distributed coding work with minimal human involvement and high efficiency?

Compiled 2026-11-24 from four group files in this directory:

| Group file | Systems | Language |
|---|---|---|
| [claude-code.md](claude-code.md) | Claude Code: subagents, agent teams, dynamic workflows, Projects; Anthropic engineering posts | English |
| [codex-cursor.md](codex-cursor.md) | OpenAI Codex; Cursor (long-running agents, scaling/self-driving posts) | Russian |
| [devin-factory-openhands.md](devin-factory-openhands.md) | Devin, Factory, OpenHands | English |
| [amp-hermes-gastown.md](amp-hermes-gastown.md) | Amp, Hermes Agent, Gas Town, Gas City | English |

## Method and rules of this file

- **No new research.** Every claim here comes from a group file, which carries the verbatim quote, the URL and the date. Source keys below resolve to URL + date in the [Source index](#source-index) at the end.
- **Certainty is kept as the group file gave it.** Vendor numbers stay "vendor-reported". Anything the group files put in "Not verified" stays there and is not used in the body.
- **Key clash.** Claude Code docs keys (`D-sub`, `D-bp`, …) and Devin keys (`D-A` … `D-L`) both start with `D-`. In this file Devin keys are renamed `DV-A` … `DV-L`. Path-based citations from the Amp/Hermes/Gas Town file get short keys (`AMP-SUB`, `HA-DEL`, `GT-REF`, …).
- **Independence.** One vendor counts as one source. All Claude Code docs and Anthropic engineering posts are **one** source (Anthropic). Codex docs and the OpenAI harness-engineering post are one source (OpenAI). Cursor's two Wilson Lin posts and its docs are one source (Cursor). Gas Town and Gas City are **one** source (same org and lineage). OpenHands docs and the CMU CAID guest post on the OpenHands blog are counted as one source (OpenHands).
- **Dates.** Docs pages of every vendor except Amp show no date; for those the only date is the retrieval date 2026-11-24. Repository claims are dated by the commit snapshot read, not by when the line was written.
- Statements marked **[engineering judgement]** in the recommended setup are mine, not from any source. They are there because the ask needs a concrete Django setup and the sources say nothing Django-specific.

---

## 1. Short answer

Across ten systems, the working pattern is the same in its core and differs in where the human and the gates sit:

1. **One planner, several fresh-context workers, one integrator.** The planner/coordinator does not implement (Cursor root planner "does no coding itself" [CU-SELF]; Hermes orchestrator "does not do the work itself" [HA-KAN]; Claude Code teams list "lead starts implementing instead of waiting" as a failure [D-teams]). Workers get only the brief, never the parent's history (Claude Code, Codex, Cursor, Amp, Hermes, OpenHands, Factory).
2. **Done is decided by something other than the worker**: a runnable check (Gas City `check` scripts, Hermes PR completion contract, Factory validation contract) and/or a separate reviewer with no shared context (Factory, Cognition, Anthropic, Hermes `/review`, OpenAI agent-to-agent review).
3. **Parallel writing is isolated or avoided.** Worktree/VM/branch per writer (Claude Code, Cursor, Devin, Hermes, CAID on OpenHands) or serial execution with targeted parallelism (Factory). Cognition reports parallel writer swarms "don't see meaningful adoption" [DV-F].
4. **Humans approve the plan and the merge; the middle runs unattended.** Exceptions on both sides: Gas Town merges to main automatically through its Refinery [GT-REF]; OpenAI's internal team lets agents "squash and merge their own pull requests" [OAI-HE]; Devin and Claude Code teams auto-approve child plans by default [DV-A, D-teams].
5. **Enforcement is uneven.** Every system has some hook or policy layer, but defaults are often advisory or fail-open (Cursor hooks fail-open by default [CU-HOOKS]; Codex calls hooks "a useful guardrail, not a complete enforcement boundary" [CX-HOOKS]; OpenHands' "read-only" explorer is read-only by prompt only [O-S]; Gas City's Claude harness defaults to unrestricted permissions and `effort = max` [GC-CA]).
6. **Model routing is per role in config, but the default is "inherit the parent"** almost everywhere. Sources disagree on which role to cheapen, and nobody publishes a controlled coding measurement of role-based routing.
7. **Plan critique by another agent before code is rare and never mandatory by default.** It exists as opt-in formulas (Gas Town `mol-plan-review`, Gas City `plan-review`), a workflow example (OpenHands), or a documented pattern (Claude Code workflows). The common form of plan critique is **human approval of a plan** (Cursor long-running, Factory Missions/Spec Mode, Gas City `review_mode`).

### Common pattern at a glance

Diagram legend (all diagrams are Mermaid and render on GitHub): red rounded = human step; blue = LLM agent; orange = LLM reviewer / judge / critic; green = deterministic check, script or gate; purple = durable store (files, queue, ledger); grey dashed = removed, non-gating or absent. Dotted arrows = optional. Diagrams only redraw what the table and the group files state; they add no claims.

Composite of the patterns in R1–R8, not any single system.

```mermaid
flowchart LR

    H1(["Human: approve plan"]):::human
    P["Planner / coordinator<br/>(no feature code)"]:::agent
    B[("Briefs + shared decisions<br/>files / git / schema")]:::store
    W1["Worker 1<br/>fresh context, own worktree"]:::agent
    W2["Worker 2<br/>fresh context, own worktree"]:::agent
    C{{"Runnable check<br/>tests / script / required CI"}}:::check
    R["Fresh-context reviewer"]:::judge
    I["Integrator"]:::agent
    H2(["Human: merge"]):::human
    P --> H1 --> B
    B --> W1 & W2
    W1 & W2 --> C
    C -- fail --> W1
    C -- pass --> R
    R -- changes --> W1
    R -- ok --> I --> H2
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

---

## 2. Comparison table (items 1–7)

One row per system. Claude Code's four mechanisms are compressed into one row; the group file has a row per mechanism. Gas Town and Gas City get separate rows because they work differently, but count as one source for the rules.

| System | 1 Roles | 2 Model routing | 3 Brief and context | 4 Plan stage | 5 Verification | 6 Human involvement | 7 Enforcement |
|---|---|---|---|---|---|---|---|
| **Claude Code** (subagents, agent teams, dynamic workflows, Projects) | Main session / team lead / workflow script / project coordinator plans and integrates; subagents, teammates, workflow agents or cloud threads implement; verification is not a built-in role, a read-only reviewer subagent is a documented pattern [D-sub, D-teams, D-wf, D-proj, D-bp] | Invocation param > agent definition `model` > `CLAUDE_CODE_SUBAGENT_MODEL` > parent; **default = parent's model**; separate effort chain; docs advise Sonnet for teammates, Haiku for simple work; Projects default Opus, threads medium effort, coordinator low; teams ≈7× tokens in plan mode (no method) [D-sub, D-costs, D-bp, D-proj] | No required fields; child gets its own prompt + CLAUDE.md + git status, **no conversation history** (fork excepted); workflows can attach a JSON `schema` validated with retries; Projects threads get project instructions ≤16k chars + `MEMORY.md` [D-sub, D-wf, D-proj] | Plan mode + read-only Plan subagent; teammates' plans are **auto-approved** by default; workflows show phase list/script before launch; Projects plan gate only by instruction; no built-in plan critic [D-sub, D-teams, D-wf, D-proj] | Optional: reviewer subagent, `/code-review` in fresh subagent, `/goal` evaluator (fresh model, reads transcript only), `TaskCompleted`/Stop hooks running tests, workflow verify stages, PR auto-fix loop; user merges [D-bp, D-goal, D-hooks, D-wf, D-proj] | Spawning needs no approval; children follow parent's permission mode; workflow launch approval (per mode); in Projects approvals wait inside the thread; user merges [D-perm, D-wf, D-proj] | `tools` allowlists, deny rules, command hooks (exit 2), `SubagentStop`/`TaskCompleted`, depth/concurrency caps, worktree isolation, workflow runtime caps and schema validation; **repo hooks do not run in cloud Projects threads**; chat-stated limits "not enforced settings" [D-sub, D-hooks, D-wf, D-proj] |
| **OpenAI Codex** (product + internal team report) | Product: main thread + built-in `default`/`worker`/`explorer` + custom TOML agents; GitHub PR reviewer; auto-review = separate judge for **permission requests**, not code. Internal team: "Humans steer. Agents execute."; review mostly agent-to-agent; agents often merge own PRs [CX-SUB, CX-GH, CX-AR, OAI-HE] | Child inherits parent's model **and** reasoning effort unless spawn value or `[agents]` default or agent TOML sets it; docs suggest big model for general agents, small for narrow; auto-review on GPT-5.4 Thinking (low); no cost numbers [CX-SUB, OAI-AR-BLOG] | No brief format; `developer_instructions` + spawn prompt; AGENTS.md incl. `## Code Review Rules`; internal team: ~100-line AGENTS.md as table of contents, knowledge in `docs/` ("progressive disclosure") [CX-SUB, CX-GH, OAI-HE] | Product: no plan-critique step found. Internal: execution plans with progress/decision logs checked into the repo; critic not described [CX-CFG, OAI-HE] | PR review flags only P0/P1 and does not replace tests/branch protection; rule-guided review 98% vs 58.3% (vendor eval); internal: agent review loop until reviewers satisfied, custom linters with remediation text, per-worktree app/logs/metrics, "minimal blocking merge gates", flakes re-run [CX-GH, CX-RULES, OAI-HE] | Sandbox modes + approval policy; auto-review replaces human on permission prompts, fails closed, stops after 3 consecutive / 10 of 50 denials; non-interactive child needing approval fails back to parent; internal: humans only "when judgment is required" [CX-SEC, CX-AR, CX-SUB, OAI-HE] | 14 hook events, deny / exit 2; managed `requirements.toml` users cannot override; custom agents cannot override sandbox/approval; read-only by instruction is **not** a sandbox; internal: architecture layers enforced by linters and structural tests [CX-HOOKS, OAI-SAFE, CX-SUB, OAI-HE] |
| **Cursor** (product + research harness) | Research harness (final form): root planner (no coding) → sub-planners → workers on own repo copy; judge and integrator were tried and **removed**. Product: long-running agents with "multiple different agents checking each other's work"; Cloud Agents coordinator + workers; built-in Explore/Browser subagents [CU-SCALE, CU-SELF, CU-LRA, CU-RN, CU-SUB] | Subagent `model: inherit` by default; bracket params (effort, fast); fallback by plan/admin policy; research: "model best suited for each role", GPT-5.x preferred over Opus 4.5 for long autonomy, no per-role mapping given; 5 parallel subagents ≈5× tokens [CU-SUB, CU-SCALE, CU-SELF] | Subagent starts with clean context, parent passes what's needed; worker handoff to planner includes "notes, concerns, deviations, findings"; "Constraints are more effective than instructions"; AGENTS.md read by Cloud Agents [CU-SUB, CU-SELF, CU-SETUP] | Long-running: agent proposes plan and **waits for human approval**; research: static plan replaced by recursive planning; no plan critic [CU-LRA, CU-SELF] | Research: 100% green per commit caused serialization, accepted a small constant error rate; product: cross-check against plan, PR by default, push after tests [CU-SELF, CU-LRA, CU-RN] | Plan approval + spend limit, then hours/days unattended; research run a week without intervention [CU-LRA, CU-CLOUD, CU-SELF] | 21 hook events, layered Enterprise→User, deny > ask > allow, exit 2 blocks, **fail-open by default** (`failClosed` option); `readonly: true` subagents; worktree/VM isolation; nesting limited [CU-HOOKS, CU-SUB] |
| **Devin** | Managed Devins: coordinator session scopes, monitors, resolves conflicts, compiles; children are full Devins in own VMs. Dynamic workflows: a deterministic Python script orchestrates agents. Devin Review as separate reviewer [DV-A, DV-B, DV-D, DV-G] | `devin_mode` per session (normal/fast/lite/ultra/fusion/swe-2-*), org default when omitted; workflow agents can be pinned to a mode (Lite for classification); inheritance of mode not stated; workflows "far more ACUs" [DV-I, DV-B] | Only `prompt` required; optional repos, knowledge, secrets, playbook, ACU cap, mode, JSON Schema structured output (≤64 KB); separate-VM children hand off code via git branches; shared-VM writers must get non-overlapping paths [DV-I, DV-B] | No plan approval stated for managed Devins; workflow script is the plan; child launches and workflow runs **auto-approved by default**, switchable [DV-A, DV-B] | Children run own tests; workflow verify stages / "repeat until it passes three consecutive runs"; Devin Review + Auto-Fix; reviewer works best with no shared context [DV-D, DV-B, DV-G, DV-F] | Unattended by default; Devin never commits on a user's behalf without the user initiating; merge is human; workflow budget up to 7 days [DV-A, DV-G, DV-B] | `structured_output_required` (default true) forces schema'd final output, SDK rejects mismatches; CLI lifecycle hooks (PreToolUse/Stop block; applicability to cloud sessions not stated); mandatory org security profiles [DV-I, DV-J, DV-K] |
| **Factory** (Missions, droids, Spec Mode) | Orchestrator plans, writes validation contract and features; workers implement one feature each in a fresh session (programmatic serial runner); scrutiny + user-testing validators that "don't implement fixes"; subagents cannot spawn subagents [F-2, F-6] | Separate model + effort for orchestrator, worker, validator; vendor table: Opus 4.6 orchestration, Sonnet/Opus 4.6 implementation, GPT-5.3-Codex validation (different vendor), Kimi K2.5 research; subagents `inherit` → complexity tier → parent; missions ≈12× tokens (median, vendor) [F-5, F-1, F-6] | Droid: `name` + prompt; Task tool: `subagent_type`, `description`, `prompt`; Missions: `validation-contract.md`, `features.json` (features claim assertion IDs), `services.yaml`, AGENTS.md; git = source of truth [F-6, F-2, F-1] | Interactive planning: orchestrator asks until unambiguous, writes the validation contract **before** features; **human approves the plan**; Spec Mode read-only planning + `ExitSpecMode` approval [F-3, F-2, F-11] | Tests-first workers; validation each milestone; fix features until pass (2–4 rounds in one vendor-reported mission); validators skippable (`skipScrutiny`, `skipUserTesting`); PR review droid skips style [F-2, F-5, F-13] | Approve plan, then unattended at High autonomy; pause/redirect possible; `droid exec` read-only by default [F-3, F-8, F-9] | 9 hook events, exit 2 blocks, `onFailure: block`, org-managed hooks highest; per-droid tool categories; `permissionRules` block with no override even with skip-permissions; org autonomy caps [F-7, F-6, F-8] |
| **OpenHands** (Software Agent SDK) | Parent calls task tool, sub-agent runs **synchronously**; `workflow` tool runs Python map/reduce/pipeline over sub-agents; `ask_oracle` advisor; published practice: human-led parallel PRs, CAID manager + engineers in worktrees, refactor agent + critique agent [O-1, O-S, O-7, O-8, O-10] | Sub-agent LLM = copy of parent's unless `model` set; own cost metrics; budget/iterations/confirmation inherit unless set; MCP always inherited; RouterLLM per request; workflow concurrency default 8, "2–4 for LLM-heavy" [O-S, O-11] | `prompt` required, `subagent_type`, `description`, `resume`; returns `task_id`, `status`, text; experimental `TaskOutcome` status enum (success/partial_success/blocked/failed/unknown); fresh conversation per sub-agent [O-S, O-1] | Planning preset writes `PLAN.md` with fixed sections incl. "TESTING AND VALIDATION"; adversarial plan critique only as an example in the workflow tool description [O-S] | Trajectory critic model (refinement off by default, ≤3 iterations); benchmark-trained critic near random, production-trained AUC 0.58–0.69 (vendor); script or LLM verifiers; CI + human PR review in practice [O-9, O-6, O-7] | Confirmation policy always / never / risky per conversation or sub-agent; human reviews each PR in published practice; "I currently max out at around 5 agents" [O-4, O-S, O-7] | Hooks (PreToolUse/Stop block via exit 2); security analyzers that **do not prevent execution**; documented bypass of analyzer and confirmation; sub-agent tools kept within parent's [O-S, O-3, O-4, O-5] |
| **Amp** | Main agent plans and implements; Task subagent with skills (search, research, **review**, **plan**); Oracle plugin (read-only reviewer/advisor); Agent-to-Agent threads; Handoff is a prompt pattern; no integrator/verifier role [AMP-SUB, AMP-TOOLS, AMP-THR] | Subagents run **same model and effort** as parent thread; Oracle model set in plugin file; default Staff Pick "Claude Opus 5.5"; model switch costs a cache miss; no numbers [AMP-SUB, AMP-MS] | Subagents get only the main agent's instructions, own context window, summary back; no required fields; AGENTS.md reach to subagents ambiguous [AMP-SUB, AMP-AGENTS] | No gate; planning is a Task skill [AMP-TOOLS] | Review skill / Oracle on explicit prompt (deliberately not pushed in system prompt to save cost); no built-in test or merge gate; `agent.end` continue example runs tests [AMP-OR, AMP-PLUG] | **No tool approval by default**; headless `-x`/`-ox`; plugins can `requireHuman` [AMP-TOOLS, AMP-EXEC, AMP-PLUG] | Plugin `tool.call` allow/reject/modify/synthesize; admin model allowlist; continue chain capped at 5; headless runs can start before plugins load unless `--plugin-ready-timeout` [AMP-PLUG, AMP-AM, AMP-EXEC] |
| **Hermes Agent** | `delegate_task` parent → leaf children (orchestrator children optional, depth 1 default); Kanban: orchestrator profile + worker profiles + auto-decomposer + optional reviewer profile; `/review` independent full-privilege reviewer; with worktree isolation "The parent reviews or merges each branch" [HA-DEL, HA-KAN] | Children inherit parent model, provider, credentials; global `delegation.model`; per-task routing via plugin `model_map`/`profile_routes` (refuses unroutable, "never a silent switch"); docs recommend "frontier planner, inexpensive workers"; no numbers [HA-DEL, HA-KAN] | `goal` + `context` (+ images, `output_schema`, `role`); "completely fresh conversation"; project context files embedded; fixed summary template (what it did, found, files modified, issues); Kanban card + comments; metadata keys `changed_files`, `verification`, `blocked_reason`, `residual_risk` … are convention, not schema [HA-DEL, HA-KAN] | No mandatory plan critique; decomposer produces a task graph without critique [HA-KAN] | **PR completion contract**: card cannot complete unless required checks pass at exact head; "A commit or diff alone never automatically completes a task"; goal-mode judge per turn (fail-open on judge error); `/review` runs code; hard timeouts tried and removed [HA-KAN, HA-DEL] | `approvals.mode` smart (LLM risk triage) / manual / off; cron, one-shot, unattended default **deny**; children cannot ask the user [HA-SEC, HA-DEL] | No model-facing toolsets param (child cannot exceed parent); leaf tool blocklist; depth 1, concurrency 10, one-shot cap 2, `max_iterations` 250; deny globs on normalized commands; shared completion gate; failure circuit breaker (2) [HA-DEL, HA-SEC, HA-KAN] |
| **Gas Town** | Mayor (coordinator); Polecats (workers, ephemeral sessions); **Refinery** = merge queue integrator + gates (Bors-style bisect); Witness/Deacon/Dogs supervision; human = Crew / Overseer [GT-README, GT-POLECAT, GT-REF] | `role_agents` per role; cost tiers: `standard` Opus for all roles; `economy` **keeps Opus on workers**, downgrades patrol roles to Sonnet/Haiku; per-step model constraints partly implemented; eval suite exists, no results in repo [GT-PROVIDER, GT-TIER, GT-MAM, GT-EVAL] | Work = bead on the agent's hook + formula checklist injected by `gt prime` via SessionStart/PreCompact hooks; rig vars for setup/typecheck/test/lint/build commands [GT-PROP, GT-POLECAT, GT-HOOKS] | Opt-in: `mol-plan-review` 5 lanes (completeness, sequencing, risk, scope-creep, testability) + synthesis with go/no-go; `mol-idea-to-plan` with one human gate; default polecat flow has **no** plan critique [GT-PLANREV, GT-I2P] | Polecat self-review + build check + pre-verify after rebase; Refinery runs gates on merged stack, bisects; LLM quality review **measurement-only, does not gate merges**; pre-existing failures filed, merge proceeds [GT-POLECAT, GT-REF] | Merge to main automatic via Refinery; agent PR creation blocked; human via escalation levels (email/SMS) [GT-REF, GT-GUARD, GT-ESC] | Claude Code `PreToolUse` guards exit 2 (no PRs / feature branches, dangerous commands); Stop hook auto-runs `gt done`; scheduler cap on polecats; per-role generated settings [GT-GUARD, GT-STOP, GT-HOOKS, GT-README] |
| **Gas City** | Formula stages bound to roles: requirements-planner → design-author → review-synthesizer (plan review) → task-decomposer → implementation-worker → implementation-reviewer → run-operator → publisher; the orchestrator is the `gc` engine, "never an agent" [GCP-ROLES, GCP-BUILD, GC-UF] | Per-agent `option_defaults` model + effort, provider-wide defaults, patches; Claude harness **defaults to `effort = max` and unrestricted permissions**; shipped roles set no model [GC-CA, GCP-ROLES] | Schema-validated artifacts between stages (front matter + required sections + status enum); launch vars carry artifact paths [GCP-SCHEMA, GCP-BUILD] | **Yes**: `plan-review` before `decompose` ("Approve implementation plan"); `review_mode` report / agent / interactive [GCP-BUILD, GCP-PLAN] | 3-lane review → synthesize → fix loop, orchestrator check script decides (max 6); "done when your script says so, not when the agent says so"; voting exists but unused by the pack [GC-UF] | `interaction_mode` default interactive; `push` and `open_pr` default false; merge to main not in the formula [GCP-BUILD, GCP-PUB] | Formula compiler (`needs`, `check`, `max_attempts`); artifact schemas + validator; tool-level permissions unrestricted by default [GC-UF, GC-CA] |

### 2.1 Flow diagrams per system

Same legend as above. One diagram per mechanism where a system has several.

#### Claude Code

Sources: [D-sub, D-teams, D-wf, D-proj]

*Subagents*

```mermaid
flowchart LR
    M["Main session<br/>plans + integrates"]:::agent
    S1["Subagent<br/>no history, model = parent unless set"]:::agent
    S2["Subagent<br/>optional isolation: worktree"]:::agent
    RV["Reviewer subagent / code-review<br/>(pattern, optional)"]:::judge
    M -- "delegation message" --> S1 & S2
    S1 & S2 -- "summary" --> M
    M -.-> RV
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

*Agent teams (experimental)*

```mermaid
flowchart LR
    L["Lead"]:::agent
    TL[("Shared task list<br/>+ mailboxes")]:::store
    T1["Teammate"]:::agent
    T2["Teammate"]:::agent
    TC{{"TaskCompleted hook<br/>e.g. run tests"}}:::check
    L --> TL --> T1 & T2
    T1 -. "plan: auto-approved" .-> L
    T1 & T2 --> TC
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

*Dynamic workflow*

```mermaid
flowchart LR
    U1(["User approves<br/>phases / script"]):::human
    SC["JS script<br/>decides what runs"]:::check
    A1["agent() + schema"]:::agent
    A2["agent() + schema"]:::agent
    VF["verify / vote stage"]:::judge
    U1 --> SC --> A1 & A2 --> VF
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

*Projects*

```mermaid
flowchart LR
    CO["Coordinator<br/>Opus, low effort"]:::agent
    TH["Thread = cloud session<br/>branch + PR, medium effort"]:::agent
    AF["PR auto-fix loop<br/>CI + review comments"]:::check
    U2(["User merges"]):::human
    CO --> TH --> AF --> U2
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

#### OpenAI Codex

Sources: [CX-SUB, CX-AR, CX-GH, OAI-HE]

*Codex product*

```mermaid
flowchart LR
    MA["Main agent"]:::agent
    SW["worker / explorer / custom TOML<br/>inherits model + effort"]:::agent
    PRQ["Permission request<br/>(outside sandbox, network)"]:::agent
    AR["Auto-review agent<br/>fails closed"]:::judge
    GH["@codex review<br/>P0/P1 only"]:::judge
    BP{{"Tests, branch protection,<br/>required approvals"}}:::check
    MA --> SW -- "results" --> MA
    SW --> PRQ --> AR
    AR -- "3 consecutive / 10 of 50 denials" --> STOP(["turn stops"]):::human
    MA --> GH --> BP
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

*OpenAI internal team (harness-engineering post)*

```mermaid
flowchart LR
    HS(["Humans steer:<br/>priorities, acceptance criteria"]):::human
    AG["Codex writes + opens PR"]:::agent
    LR["Agent reviewers<br/>loop until satisfied"]:::judge
    LT{{"Custom linters +<br/>structural tests"}}:::check
    MG["Minimal blocking gates<br/>agent often merges"]:::agent
    HS --> AG --> LR --> LT --> MG
    LT -- "remediation text" --> AG
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

#### Cursor

Sources: [CU-SELF, CU-LRA]

*Research harness, final form*

```mermaid
flowchart LR
    RP["Root planner<br/>no coding"]:::agent
    SP["Sub-planners"]:::agent
    W1["Worker<br/>own repo copy"]:::agent
    W2["Worker<br/>own repo copy"]:::agent
    JD["Judge"]:::removed
    IN["Integrator"]:::removed
    RP --> SP --> W1 & W2
    W1 & W2 -- "handoff: done, concerns,<br/>deviations, findings" --> SP
    JD ~~~ IN
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

*Product: long-running agents*

```mermaid
flowchart LR
    PL["Agent proposes plan"]:::agent
    HA(["Human approves plan<br/>+ spend limit"]):::human
    EX["Agents execute and<br/>check each other vs plan"]:::judge
    PR["PR by default<br/>push after tests"]:::check
    PL --> HA --> EX --> PR
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

#### Devin

Sources: [DV-A, DV-B, DV-D, DV-F, DV-G]

*Managed Devins*

```mermaid
flowchart LR
    CD["Coordinator session<br/>scopes, monitors, resolves conflicts"]:::agent
    C1["Child Devin<br/>own VM, runs own tests"]:::agent
    C2["Child Devin<br/>own VM, runs own tests"]:::agent
    CD -- "prompt, playbook, ACU cap<br/>(auto-approved by default)" --> C1 & C2
    C1 & C2 -- "git branches" --> CD
    CD --> DR["Devin Review<br/>no shared context + Auto-Fix"]:::judge
    DR --> HM(["Human merges"]):::human
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

*Dynamic workflow*

```mermaid
flowchart LR
    PY["Python script = plan<br/>(auto-approved by default)"]:::check
    AA["agent() calls<br/>structured output, JSON Schema"]:::agent
    VL{{"verify until 3 consecutive passes<br/>or no new fixes"}}:::check
    PY --> AA --> VL
    VL -- "fail" --> AA
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

#### Factory Missions

Sources: [F-2, F-3, F-4]

```mermaid
flowchart LR

    U(["User + orchestrator<br/>planning dialogue"]):::human
    OR["Orchestrator<br/>asks until unambiguous"]:::agent
    VC[("validation-contract.md<br/>features.json, services.yaml")]:::store
    AP(["User approves plan"]):::human
    RN["Programmatic runner<br/>serial, one feature at a time"]:::check
    WK["Worker<br/>fresh session, tests first"]:::agent
    VS["Scrutiny validator<br/>code + trajectory"]:::judge
    VU["User-testing validator<br/>black box"]:::judge
    FX["Fix features"]:::agent
    NX["Next milestone"]:::check
    HB(["Blocked: hand back to user"]):::human
    U --> OR --> VC --> AP --> RN --> WK
    WK --> VS & VU
    VS & VU -- "issues" --> FX --> RN
    VS & VU -- "milestone passes" --> NX
    VS & VU -- "blocked" --> HB
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

#### OpenHands

Sources: [O-1, O-S, O-8, O-9, O-7]

*Software Agent SDK*

```mermaid
flowchart LR
    PA["Parent agent"]:::agent
    TT["task tool: sub-agent<br/>synchronous, model = parent unless set"]:::agent
    WT["workflow tool<br/>map / reduce / pipeline, concurrency 8"]:::check
    CR["Critic model<br/>refinement off by default, max 3"]:::judge
    PA --> TT -- "status + text" --> PA
    PA --> WT
    PA -.-> CR
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

*CAID case study (CMU, on OpenHands)*

```mermaid
flowchart LR
    MG["Manager<br/>dependency graph"]:::agent
    E1["Engineer<br/>own git worktree"]:::agent
    E2["Engineer<br/>own git worktree"]:::agent
    MG -- "structured JSON" --> E1 & E2
    E1 & E2 -- "git commits" --> MG
    MG --> FR["Manager merges<br/>+ final review"]:::judge
    HR(["Human reviews each PR<br/>(refactor practice)"]):::human
    FR --> HR
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

#### Amp

Sources: [AMP-SUB, AMP-PLUG, AMP-TOOLS]

```mermaid
flowchart LR

    U(["User picks model + effort"]):::human
    MA["Main agent<br/>plans + implements"]:::agent
    TS["Task subagent<br/>same model + effort, own context"]:::agent
    OC["Oracle plugin<br/>review / advice on explicit prompt"]:::judge
    PG{{"Plugin tool.call<br/>allow / reject / modify / synthesize"}}:::check
    U --> MA
    MA -- "instructions" --> TS -- "final summary" --> MA
    MA -.-> OC
    MA & TS --> PG
    NG["No built-in test / merge gate<br/>no tool approval by default"]:::removed
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

#### Hermes Agent

Sources: [HA-DEL, HA-KAN]

*delegate_task*

```mermaid
flowchart LR
    PR["Parent"]:::agent
    LC["Leaf children<br/>fresh conversation: goal + context only<br/>depth 1, max 10"]:::agent
    RV["/review<br/>independent reviewer, runs code"]:::judge
    PR -- "goal, context, output_schema" --> LC
    LC -- "structured summary" --> PR
    PR -.-> RV
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

*Kanban*

```mermaid
flowchart LR
    TR["Triage card"]:::store
    DC["Decomposer LLM"]:::agent
    OP["Orchestrator profile<br/>does not do the work"]:::agent
    WP["Worker profile<br/>full OS process"]:::agent
    GJ["Goal-mode judge per turn<br/>fail-open if unreachable"]:::judge
    RP["Reviewer profile<br/>request changes"]:::judge
    CC{{"PR completion contract<br/>required checks at exact head"}}:::check
    DN["Done"]:::check
    TR --> DC --> OP --> WP
    WP -.-> GJ
    WP --> RP
    RP -- "changes" --> WP
    RP --> CC --> DN
    CC -- "missing / failed" --> WP
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

#### Gas Town

Sources: [GT-POLECAT, GT-REF, GT-PLANREV, GT-ESC]

```mermaid
flowchart TB

    subgraph PLAN["Opt-in planning formulas"]
      PRV["mol-plan-review<br/>5 parallel legs"]:::judge
      SYN["Synthesis<br/>must-fix + go/no-go"]:::judge
      PRV --> SYN
    end
    MY["Mayor<br/>coordinator"]:::agent
    BD[("Bead on agent's hook<br/>+ formula via gt prime")]:::store
    PC["Polecat<br/>self-review grade B, build, pre-verify"]:::agent
    RF["Refinery merge queue<br/>gates on merged stack, bisect"]:::check
    QR["LLM quality review<br/>measurement only"]:::removed
    MN["main"]:::check
    WT["Witness / Deacon<br/>supervision, escalation chain"]:::agent
    OV(["Overseer = human<br/>escalation email / SMS"]):::human
    SYN -.-> MY
    MY --> BD --> PC -- "gt done" --> RF --> MN
    RF -- "FIX_NEEDED" --> PC
    RF -.-> QR
    WT -.-> PC
    WT -- "escalate via Mayor" --> OV
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

#### Gas City (`build-base`)

Sources: [GCP-BUILD, GC-UF]

```mermaid
flowchart LR

    E["gc engine = orchestrator<br/>(never an agent)"]:::check
    S1["prepare<br/>run-operator"]:::check
    S2["requirements<br/>requirements-planner"]:::agent
    S3["plan<br/>design-author"]:::agent
    S4["plan-review<br/>review-synthesizer"]:::judge
    S5["decompose<br/>task-decomposer"]:::agent
    S6["implement waves<br/>implementation-worker"]:::agent
    S7["review loop: 3 lanes<br/>+ synthesizer + fix, max 6"]:::judge
    CK{{"check script /<br/>schema validator decides"}}:::check
    S8["publish<br/>push, open_pr default false"]:::human
    E --> S1 --> S2 --> S3 --> S4 --> S5 --> S6 --> S7 --> CK
    CK -- "iterate" --> S7
    CK -- "approved" --> S8
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```


---

## 3. Design rules

Each rule is supported by at least two independent sources (different vendors; see Method). The strongest quote per source is given; the group files hold more.

### R1. Write a self-contained brief: the child sees nothing the brief does not say, and shared decisions are made before fan-out

- Anthropic: subagent does **not** get conversation history, files already read, or invoked skills; "If a rule must [reach the subagent] … restate it in the prompt" [D-sub]. Research system: brief needs "an objective, an output format, guidance on the tools and sources to use, and clear task boundaries"; vague briefs caused duplicated work [E-research].
- Hermes: "Workers cannot see sibling cards, so every child card body must carry every decision it depends on." [HA-KAN]; child's "only context comes from the `goal` and `context` fields" [HA-DEL].
- Cognition: "Agents assume they share state with their children when they don't." [DV-F]
- Cursor: "Subagents start with a clean context. The parent agent includes relevant information in the prompt" [CU-SUB].
- Amp: subagents "start with the instructions and context the main agent gives them rather than the full conversation" and "can't communicate with each other" [AMP-SUB].

Counter-weight: Cognition also reports managers "default to being overly prescriptive, which backfires when the manager lacks deep codebase context" [DV-F]; Cursor: "better to not instruct for things the model knows how to do" [CU-SELF]. The brief carries decisions and boundaries, not a step list.

### R2. Fix "done" as a runnable check before code, and let the check, not the worker, close the task

- Factory: orchestrator writes the validation contract **before** features; each feature claims assertion IDs [F-2].
- Anthropic: generator and evaluator negotiated a sprint contract on "what 'done' looked like … before any code was written" [E-harness]; "Give Claude something it can run that comes back pass or fail" [D-bp]; the verifier must be "nearly perfect, otherwise Claude will solve the wrong problem" [E-compiler].
- Gas City: "the step is done when your script says so, not when the agent says so" [GC-UF].
- Hermes: "A commit or diff alone never automatically completes a task"; completion requires required PR checks at the exact head [HA-KAN].
- Devin: workflow loop "repeat until it passes three consecutive runs or a round fixes nothing new" [DV-B].
- Cursor (product): agent proposes a plan and waits for approval because "A slightly wrong assumption can turn into a completely incorrect solution" [CU-LRA].

Caveat: Factory notes "Exit `0` means Droid finished, not that the task succeeded" [F-9]; Anthropic notes it is "easy to see tests pass and assume the job is done" [E-compiler]. The check must test the behaviour, not that the process ended.

### R3. Verify with an agent that did not write the code and shares none of its context; tell it what not to report

- Factory: "An agent that implemented something is worse at objectively evaluating its own work" [F-2].
- Cognition: review works best "when the coding and review agents do not share any context beforehand" [DV-F].
- Anthropic: agents "confidently prais[e] the work"; "tuning a standalone evaluator to be skeptical turns out to be far more tractable" [E-harness]; `/goal`: "completion is decided by a fresh model rather than the one doing the work" [D-goal].
- Hermes: `/review` spawns "an independent … subagent whose only job is to review" and runs code [HA-DEL].
- OpenAI: review effort pushed "agent-to-agent" [OAI-HE].
- Noise control, two sources: Anthropic reviewer prompt says "skip style" because "a reviewer that's asked to find problems will always find something" [D-bp]; Codex PR review "flags only P0 and P1 issues" [CX-GH]; Factory PR review "skips stylistic concerns" [F-13].

Caveat: Anthropic: "Claude is a poor QA agent" out of the box and "talk[ed] itself into deciding [issues] weren't a big deal" [E-harness]; OpenHands: benchmark-trained critics were "worst than random" on production [O-9]. A reviewer needs tuning against real misses.

### R4. Isolate parallel writers (worktree / VM / disjoint files); parallelise reads freely, writes cautiously

- Anthropic: teams are not worktree-isolated, so "partition the work so each teammate owns a different set of files"; same-file edits overwrite [D-teams]; `isolation: worktree` for subagents [D-sub, D-wt].
- Cognition: shared-VM writers "must be given strictly non-overlapping files or directories" [DV-B]; parallel writer swarms "don't see meaningful adoption", read-only subagents are the common pattern [DV-F].
- Factory: "Serial execution with targeted parallelization has worked better than broad parallelism." [F-1]
- OpenHands/CAID: removing git worktree isolation "causes a significant performance drop" [O-8].
- Codex: parallel agents recommended for read-heavy work, caution on parallel writes [CX-SUB].
- Hermes: children in a shared directory "can collide" [HA-DEL].

### R5. Hand work over through durable artifacts (files, git, schema-checked output), not through conversation

- Anthropic: subagents write outputs to a filesystem to avoid a "game of telephone" [E-research]; JSON feature list because the model is "less likely to inappropriately change or overwrite JSON files compared to Markdown" [E-longrun].
- Devin: code handoffs "go through git branches"; `structured_output_required` default true; SDK rejects a reply that "doesn't match the schema" [DV-B, DV-I, DV-J].
- Factory: "Externalized state", git as source of truth [F-2, F-1].
- OpenHands/CAID: "structured JSON and git commits, not free-form dialog" [O-8]; `TaskOutcome` status enum [O-S].
- Gas City: stage artifacts validated against schemas with a status enum [GCP-SCHEMA].
- Cursor: worker handoff covers "not just what was done, but important notes, concerns, deviations, findings" [CU-SELF].

### R6. Put must-hold rules into hooks, tool allowlists or policy; keep instructions for judgement. Check the fail-open defaults

- Anthropic: "If you keep adding emphasis to a CLAUDE.md line and Claude still misses it, that's a sign the line belongs in a hook"; prompt/agent hooks are not deterministic [D-bp]; chat-given limits are "not enforced settings" [D-proj].
- OpenAI: "When documentation falls short, we promote the rule into code"; linter messages "inject remediation instructions into agent context" [OAI-HE].
- Cursor: "Constraints are more effective than instructions" [CU-SELF].
- Gas Town: `PreToolUse` guards exit 2 for PR creation and dangerous commands [GT-GUARD].
- Hermes: child capabilities are structural, "the model cannot grant a child capabilities that the parent does not have" [HA-DEL].
- Factory: `permissionRules` `block` has no approval path [F-8].
- Evidence that prompt-only rules fail: OpenHands `code_explorer` is told not to modify files but has a `terminal` tool [O-S]; Codex: instructions "don't create a separate read-only sandbox" [CX-SUB].
- Fail-open defaults to switch off: Cursor hooks fail-open (`failClosed` option) [CU-HOOKS]; Factory invalid JSON fails open, `onFailure: "block"` available [F-7]; Amp headless runs can skip plugin events [AMP-EXEC]; Codex: hooks are "a useful guardrail, not a complete enforcement boundary" [CX-HOOKS]; Claude Code repo hooks do not run in cloud Projects threads [D-proj].

### R7. Set model and effort explicitly per role; the default is "same as parent" (or maximum), which is rarely what you want

- Default inherits parent: Claude Code [D-sub], Codex (model **and** effort) [CX-SUB], Cursor [CU-SUB], Amp (model and effort) [AMP-SUB], Hermes [HA-DEL], OpenHands [O-S], Factory subagents [F-6]. Gas City's Claude harness defaults to `effort = max` [GC-CA].
- Per-role config exists everywhere: Factory orchestrator/worker/validator fields [F-5]; Gas Town `role_agents` and cost tiers [GT-TIER]; Hermes `model_map` [HA-DEL]; Devin mode pinning [DV-B].
- Anthropic: a child on the same model gives "parallelism or a fresh pair of eyes … but not a smarter answer" [D-bp].
- **Sources disagree on which role to cheapen**: Hermes recommends "frontier planner, inexpensive workers" [HA-DEL]; Anthropic's research system used Opus lead + Sonnet workers [E-research] and the docs advise "Use Sonnet for teammates" [D-costs]; Gas Town's economy tier keeps Opus on **workers** and downgrades patrol roles [GT-TIER]; Factory lists "Sonnet 4.6 / Opus 4.6" for implementation and a different vendor for validation [F-1]. Cognition: with an advisor setup "the quality ceiling was set by the primary" [DV-F]. **No source publishes a controlled coding measurement of role routing.**

### R8. Keep fan-out small and bounded by config; parallel agents multiply tokens roughly linearly

- Token multipliers (all vendor-reported, method mostly not given): Anthropic multi-agent ≈15× chat [E-research], teams ≈7× [D-costs]; Factory missions ≈12× median [F-1]; Cursor 5 subagents ≈5× [CU-SUB]; Devin workflows "far more ACUs" [DV-B]; Codex "consume more tokens" [CX-SUB].
- Small-number guidance: Anthropic 3–5 teammates [D-teams]; OpenHands "2–4 for LLM-heavy workflows" [O-S] and "I currently max out at around 5 agents" [O-7]; Hermes one-shot cap 2 because most spawns were self-review re-reading the repo [HA-DEL].
- Bounds in config: Hermes depth 1 / concurrency 10 / failure limit 2 [HA-DEL, HA-KAN]; Claude Code depth 3, concurrency 20, workflow caps [D-sub, D-wf]; Gas Town `scheduler.max_polecats` [GT-README]; Amp continue chain 5 [AMP-PLUG].
- Failure when unbounded: Anthropic "spawning 50 subagents for simple queries"; "most coding tasks involve fewer truly parallelizable tasks than research" [E-research]; Cursor "Twenty agents would slow down to the effective throughput of two or three" with locks [CU-SCALE].

### Contested or below the two-source bar (not rules)

- **Single integrator / merge gate.** Cursor removed its integrator ("created more bottlenecks than it solved") and OpenAI runs "minimal blocking merge gates" [CU-SCALE, OAI-HE]. Gas Town builds the opposite, a Refinery merge queue that gates main [GT-REF]. Both report it works for them; the scale differs (hundreds of agents vs. a handful).
- **LLM judges as gates.** Gas Town: quality review is measurement-only [GT-REF]; Hermes: goal judge blocks on a negative verdict but fails open when unreachable [HA-KAN]; Cursor removed its judge [CU-SELF]; Factory validators do gate milestones [F-2]. No consensus.
- **Agent-run plan critique before code.** Opt-in in Gas Town/Gas City (one source) [GT-PLANREV, GCP-BUILD]; example only in OpenHands [O-S] and Claude Code workflows [D-wf]. Nowhere a default.
- **Remove what is not load-bearing.** Anthropic dropped context resets and sprints as models improved [E-harness]; Cursor dropped judge, integrator and a planner stage [CU-SELF]; Hermes dropped hard timeouts [HA-DEL]. Two+ sources, but the removed components differ, so it is a method, not a design rule.

---

## 4. Recommended setup: one developer, parent + 2–6 children, Django monorepo

Grounded in R1–R8. Claude Code mechanics are from the Claude Code group file. Items marked **[engineering judgement]** are not from any source.

### 4.1 Where to run it

- Run the parent as a **local Claude Code session**, children as **subagents with `isolation: worktree`** (R4) [D-sub, D-wt]. Use a **dynamic workflow** instead when the fan-out is scripted and you want the report schema enforced with retries (`schema`, up to 5 retries) [D-wf].
- Do **not** use agent teams for parallel writes: experimental, no worktree isolation, teammate plans auto-approved by default [D-teams].
- **Projects cloud threads** are convenient for unattended work, but repo hooks, `.claude/settings.json` permission rules and `.mcp.json` do not reach them [D-proj]. If you use them, every hook below becomes an instruction plus a CI required check, or run the thread through Remote Control on your machine.

### 4.2 Model per role

Roles, models and the flow between them:

```mermaid
flowchart TB

    T(["You: task"]):::human
    P["Parent: planner + integrator<br/>opus, high effort, no feature code<br/>owns settings / root urls / core"]:::agent
    EX["Explorers<br/>haiku, Read/Grep/Glob"]:::agent
    PC["Plan critic, optional<br/>opus, read-only"]:::judge
    AP(["You: approve plan"]):::human
    subgraph WTS["2-6 implementers, each in own worktree"]
      I1["apps/billing<br/>sonnet, medium"]:::agent
      I2["apps/orders<br/>sonnet, medium"]:::agent
      I3["apps/reports<br/>opus if models + migrations"]:::agent
    end
    RV["Reviewer per task<br/>opus, medium, read-only tools<br/>brief + diff + report only"]:::judge
    IG["Parent integrates<br/>dependency order, makemigrations --check"]:::agent
    CI{{"CI: full suite,<br/>migration graph"}}:::check
    MG(["You: merge"]):::human
    T --> P
    P <--> EX
    P -.-> PC
    P --> AP --> I1 & I2 & I3
    I1 & I2 & I3 -- "report.json" --> RV
    RV -- "changes_required, max 2" --> I1
    RV -- "approve" --> IG --> CI --> MG
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```


Set in `.claude/agents/<role>.md` frontmatter (`model`, `effort`, `tools`). Without it every child runs on the parent's model [D-sub] (R7).

| Role | Model / effort | Tools | Why (sources) |
|---|---|---|---|
| Parent: planner + integrator, **writes no feature code** | `opus`, high effort for planning; it is the only role that sees the whole task | all | Planner should not implement [CU-SELF, HA-KAN; failure in D-teams]; Opus lead in [E-research]; Opus orchestration in [F-1] |
| Explorer (find code, map an app) | `haiku`, or the built-in Explore | Read, Grep, Glob | "`model: haiku` for simple work" [D-bp]; read-only parallelism is safe [DV-F, CX-SUB] |
| Implementer (2–6, one per task) | `sonnet`, medium effort by default; `opus` for tasks touching models + migrations or several apps | Read, Edit, Write, Bash; `isolation: worktree` | Sonnet workers [E-research, D-costs, HA-DEL]; Gas Town keeps the top model on workers [GT-TIER], so escalate when the task is hard. **Disputed, unmeasured for coding: A/B it on your own tasks** (R7) |
| Reviewer (one per finished task, fresh context) | `opus`, medium effort | Read, Grep, Glob, plus Bash limited by hook to test commands | Separate, context-free reviewer [F-2, DV-F, E-harness]; tool restriction is enforced, prompt restriction is not [D-sub, O-S]. Optional: a different vendor's reviewer (Codex PR review) as Factory does [F-1, CX-GH] |
| Plan critic (only for tasks ≥3 children or with schema changes) | `opus`, high effort, one pass | Read, Grep, Glob | Single-lineage evidence only [GT-PLANREV, GCP-BUILD]; use the Gas Town lenses: completeness, sequencing, risk, scope creep, testability. Optional, not a rule |

Cost guard: `--max-turns` / `--max-budget-usd` for headless runs [D-bp]; cap concurrency with `CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS` [D-sub] (R8).

### 4.3 Brief template (parent → child)

Fields combine [E-research] (objective, output format, tools/sources, boundaries), [D-proj] (self-check, what to do when something is missing), [HA-KAN] (decisions carried in the brief), [CU-SELF] (constraints over instructions), [F-2] (assertions before code). Save it as `.claude/task/brief.md` in the child's worktree so hooks can read the scope.

```markdown
# Task <id>: <one-line objective>

## Objective
<What must be true when this is done, in 1–3 sentences. Not a step list.>

## Decisions already made (do not revisit)
- <e.g. "Store the flag on Organization, not User">
- <API shape, names, field types, migration strategy>

## Scope
- Write: <paths this child may edit, e.g. apps/billing/**, tests/billing/**>
- Read-only: <paths it may read for context>
- Migrations: <allowed in apps/billing only | not allowed>
- Out of scope: <what not to touch, incl. pre-existing failures elsewhere>

## Acceptance checks (must pass, run them yourself)
- `pytest apps/billing -q`  → all pass
- `python manage.py makemigrations --check --dry-run` → no changes
- <behavioural assertion, e.g. "POST /api/invoices/ with X returns 201 and Y">

## Constraints
- No TODOs, no partial implementations, no skipped or deleted tests.
- Do not fix failures outside your scope; list them in the report.

## If blocked
Say exactly what is missing and stop. Do not substitute, mock, or guess.

## Context
<Links to files, design notes, prior reports. Only what the child cannot find itself.>

## Report
Write `.claude/task/report.json` using the report template, then stop.
```

### 4.4 Report template (child → parent)

Status enum from OpenHands `TaskOutcome` [O-S]; fields from Hermes metadata convention [HA-KAN], Cursor handoff [CU-SELF], Gas City statuses [GCP-SCHEMA]. As JSON so a hook or workflow `schema` can validate it (R5); JSON also resists overwriting better than Markdown [E-longrun].

```json
{
  "task_id": "billing-03",
  "status": "success | partial_success | blocked | failed",
  "summary": "What was done, in 2-4 sentences.",
  "branch": "task/billing-03",
  "commit": "<sha>",
  "changed_files": ["apps/billing/models.py", "apps/billing/migrations/0042_invoice_flag.py"],
  "migrations_created": ["billing.0042_invoice_flag"],
  "verification": [
    {"command": "pytest apps/billing -q", "result": "pass", "summary_line": "57 passed in 12.3s"}
  ],
  "acceptance_checks": [{"check": "POST /api/invoices/ ...", "met": true, "evidence": "test_create_invoice_flag"}],
  "deviations": ["Where and why the work differs from the brief"],
  "concerns": ["Risks the parent or reviewer should look at"],
  "blocked_reason": null,
  "out_of_scope_failures": ["tests/reports/test_export.py::test_csv fails on main too"],
  "residual_risk": "What is not covered by tests"
}
```

The reviewer gets the brief, the diff and this report, never the implementer's transcript (R3), and returns `{"verdict": "approve | changes_required", "blocking": [...], "non_blocking": [...]}` with only correctness, security, data-loss and migration findings; style is out (R3).

### 4.5 Which checks are hooks and which are instructions

Rule of thumb from [D-bp]: if it must always hold and can be checked by a command, it is a `command` hook with exit 2; if it needs judgement, it is an instruction. Hooks work only in local sessions [D-proj].

One implementer's path through the hooks (local session):

```mermaid
flowchart LR

    BR[(".claude/task/brief.md<br/>scope, checks")]:::store
    ACT["Implementer tool call"]:::agent
    G1{{"PreToolUse<br/>path in Scope: Write?<br/>migrations allowed?<br/>dangerous command?"}}:::check
    DO["Edit / Bash runs"]:::agent
    STP["Implementer tries to stop"]:::agent
    G2{{"SubagentStop<br/>ruff, manage.py check,<br/>makemigrations --check,<br/>pytest owned apps"}}:::check
    G3{{"report.json valid<br/>against template?"}}:::check
    OUT["Back to parent"]:::agent
    BR -.-> G1
    ACT --> G1
    G1 -- "exit 2: blocked + reason" --> ACT
    G1 -- "allow" --> DO --> STP --> G2
    G2 -- "exit 2: one ERROR line + fix hint" --> ACT
    G2 -- "pass" --> G3
    G3 -- "invalid" --> ACT
    G3 -- "valid" --> OUT
    classDef human fill:#fde2e2,stroke:#c0392b,color:#111
    classDef agent fill:#dbeafe,stroke:#1e6fb8,color:#111
    classDef check fill:#dcfce7,stroke:#2e7d32,color:#111
    classDef judge fill:#ffedd5,stroke:#e67e22,color:#111
    classDef removed fill:#eeeeee,stroke:#999999,color:#666,stroke-dasharray:4 4
    classDef store fill:#f3e8ff,stroke:#7e22ce,color:#111
```

| Check | Mechanism | Event / where | Basis |
|---|---|---|---|
| Child edits only paths in its brief's `Scope: Write` | **Hook** | `PreToolUse` on Edit/Write, reads `.claude/task/brief.md`, exit 2 outside scope | File ownership [D-teams, DV-B]; hooks over prose [D-bp] |
| No edits under `*/migrations/*` unless the brief allows that app | **Hook** | `PreToolUse` | [D-bp] example; Django specifics **[engineering judgement]** |
| No dangerous commands: push to main, force push, `git reset --hard`, `rm -rf`, `manage.py flush`, `migrate` against non-test settings, `dropdb` | **Hook** + `permissions.deny` | `PreToolUse` on Bash | Gas Town dangerous-command guard [GT-GUARD]; deny rules [D-sub]. Command list **[engineering judgement]** |
| Implementer cannot stop until local checks pass: `ruff`, `python manage.py check`, `makemigrations --check --dry-run`, `pytest <owned apps> -x -q` | **Hook** | `SubagentStop` / `Stop`, exit 2 with a short output ending in one grep-able `ERROR` line plus how to fix | [D-bp] Stop hook; terse output [E-compiler]; remediation text [OAI-HE]. Block cap is 8 [D-bp] |
| Report exists and matches the template | **Hook** (validate JSON) or workflow `schema` | `SubagentStop`, or `agent(..., {schema})` | Schema-enforced output [DV-I, D-wf, GCP-SCHEMA] |
| Reviewer cannot edit | **Tool allowlist** | `tools: Read, Grep, Glob` in agent file | Enforced tools vs prompt [D-sub, O-S, CX-SUB] |
| Concurrency and depth | **Config** | `CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS`, spawn depth | R8 |
| Full test suite on the integrated branch, migrations graph consistent | **CI required check** on the PR | GitHub branch protection | Required checks as completion gate [HA-KAN]; Codex review doesn't replace them [CX-GH] |
| Merge to main | **Human** | You merge the PR | Human merge in Claude Code Projects, Devin, OpenHands practice [D-proj, DV-G, O-7] |
| Decisions, scope, "don't fix pre-existing failures elsewhere" | Instruction (brief) | — | Gas Town polecats don't fix main [GT-POLECAT]; judgement |
| "If blocked, say what is missing and stop" | Instruction (brief) | — | [D-proj] |
| Plan approval before fan-out | Instruction to the parent ("show me the task list and briefs, wait") | — | Human plan approval [CU-LRA, F-3]; Projects plan gate is by instruction [D-proj] |
| Reviewer scope ("only blocking issues, skip style") | Instruction (reviewer prompt) | — | [D-bp, CX-GH, F-13] |

### 4.6 Django-specific points [engineering judgement, not from sources]

- **Migrations are the main merge conflict.** Two children adding migrations to the same app create two leaf nodes. Allow migrations in at most one child per app per batch; the parent runs `makemigrations --check` and `migrate --plan` after integration.
- **Test databases.** Parallel worktrees on one Postgres need distinct test DB names (e.g. per-worktree `DATABASES['default']['TEST']['NAME']` from an env var set in the worktree), or tests collide.
- **Settings and secrets.** Worktrees need `.env`; Claude Code copies files listed in `.worktreeinclude` [D-wt].
- **Partition by Django app**, not by layer: an app is a natural file-ownership unit for R4.
- **Shared files belong to the parent.** `config/settings/**`, root `urls.py`, shared `core/` code: no child writes them; a child that needs a change lists it in the report and the parent makes it during integration. (Same choice in the Hermes research, §6.4.)

### 4.7 Run loop

```mermaid
sequenceDiagram
    autonumber
    actor You
    participant P as Parent (opus)
    participant E as Explorers (haiku)
    participant I as Implementers x2-6 (sonnet, worktrees)
    participant R as Reviewer (opus, fresh)
    participant CI as CI
    You->>P: task
    P->>E: map affected apps
    E-->>P: file maps
    P->>You: plan, task list, briefs with acceptance checks
    You->>P: approve
    par one per Django app
        P->>I: brief.md
        I->>I: work until Stop hook passes
        I-->>P: report.json
    end
    loop per task, max 2 rounds
        P->>R: brief + diff + report
        R-->>P: approve or changes_required
        P->>I: fix list (if needed)
    end
    P->>P: merge branches in dependency order, makemigrations --check
    P->>CI: open one PR
    CI-->>You: full suite result
    You->>You: merge
```


1. Parent explores (Haiku explorers), writes the plan: task list, decisions, briefs with acceptance checks. You approve (R2).
2. Optional plan critic for big or schema-changing work.
3. Parent spawns 2–6 implementers in worktrees; each stops only when its Stop hook passes and its report is valid.
4. One fresh reviewer per task; `changes_required` goes back to the same implementer once or twice, then to you (bounded loop, R8).
5. Parent merges branches in dependency order, runs the scoped checks, opens one PR. CI runs the full suite; you merge.
6. Start small: one child first, inspect, then scale [D-proj].

---

## 5. Reported failure modes across systems (item 8, condensed)

| Failure | Reported by |
|---|---|
| Coordinator does the work itself, or declares done early | Claude Code teams [D-teams]; Cursor overloaded executor "claim premature completion" [CU-SELF] |
| Worker marks work done without real end-to-end test | Anthropic [E-longrun, E-compiler]; Factory "Exit `0` means Droid finished" [F-9] |
| Self-review praises own work | Anthropic [E-harness]; Factory [F-2] |
| Parallel workers inconsistent or conflicting | Cognition [DV-E]; CAID rename collision [O-8]; Factory, Cursor "conflict, duplicate work, and drift" [F-1, CU-SCALE] |
| Locks / shared state throttle throughput | Cursor [CU-SCALE] |
| One huge task: agents spin or all hit the same bug | OpenHands [O-7]; Anthropic compiler [E-compiler] |
| Drift and tunnel vision on long runs; need fresh starts | Cursor [CU-SCALE, CU-LRA]; Cognition [DV-D]; OpenAI pattern drift [OAI-HE] |
| Threads guess or stall instead of asking | Claude Code Projects [D-proj]; Gas Town "Mail Witness, don't guess" [GT-POLECAT] |
| Requiring 100% green per commit serialises everything | Cursor [CU-SELF] |
| Hard timeouts kill busy children | Hermes (removed) [HA-DEL] |
| Over-spawning (self-review children, 50 subagents) | Hermes [HA-DEL]; Anthropic [E-research] |
| Enforcement silently not applied (fail-open, plugins not loaded, hooks not in cloud) | Cursor [CU-HOOKS]; Amp [AMP-EXEC]; Claude Code [D-proj]; OpenHands bypasses [O-4] |

---

## 6. Comparison with the Hermes research (Сравнение с исследованием Hermes)

Input: `agent_distributed_work_2026-11-22.md`, the same research ask run in Hermes Agent, read dates 2026-11-22, uploaded by Roman on 2026-11-24 (not committed to the repo). Its own method note says it spot-checked 9 URLs by exact phrase and that "the remaining ~100 claims rest on the subagent's report of pages it opened". For this synthesis it is therefore a **secondary source**: where it agrees with a group file, the group file's primary citation stands; where only Hermes makes a claim, the claim goes to "Not verified" (7.6), not into the body. Nothing below raises any source's certainty.

### 6.1 Where both agree

- **Core rules.** Hermes's R1 (one writer per area), R2 (fresh-context verifier), R3 (brief as contract), R4 (deterministic enforcement), R7 (cap fan-out) and R8 (plan approval common, plan critique rare) match our R4, R3, R1/R2, R6, R8 and the "plan critique" finding in §1 and §3.
- **Specific facts confirmed by both independently**: Claude Code teammate plans auto-approved without the lead reading them; teams ≈7× tokens and "Sonnet for teammates"; Anthropic 90.2% / ≈15× (both treat as vendor-reported); Codex child inherits model **and** effort; Codex review rules "don't replace tests, branch protections, or required approvals"; Cursor subagents start with a clean context and workers return a structured handoff; Devin coordinator role, `structured_output_required` default true, JSON Schema ≤64 KB, child sessions and workflows auto-approved by default; Factory per-role model/effort settings, validation contract with assertion IDs, plan approval before Mission Control, Slack-clone mission figures (16.5 h, 185 runs, 81 issues, 21 fix features = 34.4%); Hermes children get a fresh conversation, PR completion contract on exact-head required checks, "a commit or diff alone never automatically completes a task", "frontier planner, inexpensive workers" as Hermes's stated strategy; Gas Town Refinery as sole integrator, polecats never push to main, `mol-plan-review` five legs + go/no-go, one human gate in `mol-idea-to-plan`; OpenHands sub-agent `model: inherit`, planning preset writing PLAN.md, critic refinement at 60% / ≤3 iterations.
- **Recommended setup.** Both land on the same shape: Opus-class parent that does not write feature code, fresh Opus-class reviewer, Sonnet-class implementers, cheap explorer; partition by Django app; JSON report with status, commands, acceptance evidence, deviations; `Stop`/`SubagentStop` hook running tests + lint, `PreToolUse` scope and migration guards, `makemigrations --check --dry-run`.

### 6.2 Where they contradict

| Topic | Our group files | Hermes | Resolution |
|---|---|---|---|
| Claude Code Projects | Documented: coordinator + threads, defaults, limits [D-proj] | "no feature named 'Projects' for organising agent work exists on any page read" | Ours stands: Hermes did not read `claude-projects.md`; absence on other pages is not evidence |
| Gas City | Separate repo `gastownhall/gascity` (commit `9285cfb`, 2026-11-24) and packs repo, read in source [GC-UF, GCP-*] | "unconfirmed as a shipped product … only a design doc" | Ours stands: primary repo read. Hermes read only `steveyegge/gastown` HEAD |
| Which Gas Town role gets the cheap model | Code: `economy` tier **keeps Opus on workers**, downgrades patrol roles [GT-TIER] | Design doc `witness-at-team-lead.md`: "Sonnet for polecats and Opus only for the witness lead" | Both may be true: shipped code vs. a design proposal. Ours is code at a pinned commit; Hermes's is a design doc we did not read. Hermes uses it to support "cheap workers" as a rule; we keep that question **disputed** (R7) |
| "Frontier planner, cheap workers" as a rule | Disputed: Gas Town code and Factory's "Sonnet/Opus" for implementation point the other way; no controlled coding measurement [R7] | Stated as rule R6 with Devin Fusion and Gas Town as support | We do not adopt it as a rule. Devin Fusion numbers (only in Hermes) would be the first cost/quality measurement for role routing, but are unverified here |
| Amp Oracle "never edits files" | Quoted from Models & Subagents (2026-11-12) [AMP-SUB] | Spot-check: sentence "did not appear on the models-and-subagents page" | Unresolved. Hermes fetched a `/docs/markdown/…` URL, we fetched `/docs/…`; page versions may differ. Moved to Not verified |
| Amp AGENTS.md for subagents | Ambiguous sentence, left unconfirmed [AMP-AGENTS] | Reads it as: repo AGENTS.md applies, workspace-global guidance does not apply to subagents | Hermes's reading is plausible but is one reading of the same ambiguous text; stays unconfirmed |
| Cursor research harness roles | Final form: planner → sub-planners → workers; judge and integrator removed [CU-SELF] | Adds "a neutral third-party conflict resolver" and decorrelated review lenses, citing a different post (`agent-swarm-model-economics`) | Not a contradiction of what we read; a later or different post we did not read. Hermes-only |
| Cursor blog dates | CU-SCALE 2026-01-14, CU-SELF 2026-02-05, CU-LRA 2026-02-12 | "Blog posts carried no article-level dates" | Ours stands: dates read from the pages |
| Hermes orchestrator profile without terminal/file tools | "Suggested" in the Kanban docs [HA-KAN] | Stated as how the orchestrator lane is configured (kanban-worker-lanes page) | Different pages; we keep "suggested" until the lanes page is read |
| Devin Review as required check | Back half of the page was model-summarized → Not verified [DV-G] | States commit status can be a required check via branch protection | Two independent reads now agree, but neither is a verbatim quote we hold. Stays Not verified, noted as corroborated |

### 6.3 Claims only in our group files

Claude Code dynamic workflows details and Projects; Anthropic E-harness/E-longrun/E-compiler lessons (sprint contract, evaluator tuning, components removed as models improved); Codex auto-review (judge for permission requests, fail-closed, denial limits) and the OpenAI harness-engineering post (agent-to-agent review, "minimal blocking merge gates", AGENTS.md as table of contents); Cursor research harness removing judge and integrator, "100% correctness … caused major serialization"; Factory "Serial execution with targeted parallelization" and "worse at objectively evaluating its own work"; OpenHands workflow tool, `TaskOutcome` enum, SubAgentScope, critic AUC history, CAID worktree ablation, security-analyzer bypasses; Hermes removal of hard timeouts, one-shot cap 2; Gas Town Refinery's measurement-only LLM review, cost tiers, PreToolUse guards; all of Gas City.

### 6.4 Claims only in the Hermes research

These are **not** used in sections 1–4. Listed in 7.6 as Not verified. The ones that would change a recommendation if confirmed are marked ★.

- ★ Devin Fusion: frontier lead + cheap sidekick, default Opus 5.5 Medium + SWE-2 Medium; 63.1 at $1.35/task vs 63.6 at $3.51; 88% of Cognition's internal merged PRs via the router; Adaptive router at $0.50/$2.00 per 1M tokens.
- ★ Gas Town design doc: "Witness doesn't implement" was enforced by CLAUDE.md and "agents can and do violate this under pressure" (would be a direct case for R6).
- ★ Cursor Bugbot defaults to a **neutral** check conclusion, so requiring the status alone blocks nothing unless `fail-on-unresolved-issues` is set; Cursor approval agent waits ~8 min for Bugbot/Security.
- ★ Codex brief fields Goal / Context / Constraints / "Done when" (best-practices page); `max_concurrent_threads_per_session = 8`; AGENTS.md chain with 32 KiB cap; Starlark `.rules` with `prefix_rule`.
- ★ OpenHands "software factory": four automations with separate tokens, reviewer "can publish findings and statuses but cannot push code"; `pre-commit.sh` superseded by Stop hooks; stuck detector on by default.
- Cursor router: "above Fable-level satisfaction at 68% lower cost"; swarm planners on the smartest models, workers on cheaper ones; decorrelated review lenses.
- Amp: internal evals Opus 5.5 65% vs GPT-5.6 Sol 61%; Rush 2.0 44% at $0.58/task; Ship flow (rebase, full suite, ignore a failing test only if it also fails on base); `amp.permissions` rules; orb concurrency burst 20 then one per five minutes.
- Devin: playbook sections (Procedure, Specifications, Forbidden Actions, Required from User); API prompt ≤2,083 chars; AGENTS.md ≤16 KiB; testing mode video recordings.
- Factory: hierarchical settings where lower layers may only extend, never weaken; Workstreams and their human-needed states; 63 workers / 27 validators in the Slack-clone mission; "three management layers … starts to feel like a bureaucracy".
- Hermes: `output_schema` validated with exactly one correction turn; lifecycle API fail-closed; 90%-of-iterations checkpoint.
- Gas Town: `code-review` convoy (gate = 4 legs, full = 10); escalation re-escalates after 4 h; scheduler motivated by "slinging N beads spawns N polecats simultaneously…".
- Hermes's own recommendations not in ours: **at most 3 concurrent writers**; parent owns shared files (`config/settings/**`, root `urls.py`, `core/`); a mechanical-worker role on a cheap model. These are design choices, not source claims; the shared-files rule is folded into 4.6 as engineering judgement.

### 6.5 Effect on this synthesis

- No rule in §3 changes. R7 stays "disputed" despite Hermes's stronger wording; the Devin Fusion numbers are the evidence to check first if the question matters.
- §4.6 gains the parent-owns-shared-files point (engineering judgement, consistent with R4).
- Highest-value follow-up checks against primary sources: Devin Fusion blog and docs, Gas Town `witness-at-team-lead.md`, Cursor Bugbot docs, Codex best-practices page, OpenHands software-factory page.

---

## 7. Not verified

Merged from the four group files, plus synthesis-level caveats and Hermes-only claims. None of these were used as fact in sections 1–4.

### 7.1 Synthesis-level

- **Every number in this file is vendor-reported** and mostly without method: token multipliers (Anthropic 15×, 7×; Factory 12×; Cursor 5×), Anthropic's 90.2% research gain, Codex rule-guided review 98% vs 58.3%, OpenHands critic AUC and Best@8, CAID +14.3/+26.7, Factory mission statistics. None were reproduced.
- **No source measured role-based model routing on coding tasks.** The model-per-role table in 4.2 is a reasoned default, not a measured optimum.
- The Django points in 4.6 and the command lists in 4.5 marked [engineering judgement] are not from any source.
- Model names (Opus 5.5, GPT-6.x, Composer 2.5, etc.) are taken from the vendors' pages only and were not cross-checked.

### 7.2 Claude Code (from claude-code.md)

- "Agent teams" in the C compiler post [E-compiler] is a custom bash/Docker/git harness, not the Claude Code agent-teams feature; any lineage between them is not stated.
- 90.2% and 15× [E-research] are for claude.ai Research on Claude 4 models, not coding.
- "~7x more tokens" for agent teams [D-costs]: no methodology, model or task set.
- Projects coordinator behaviour beyond the docs page is not publicly documented.
- Feature release dates: CHANGELOG has versions without dates; version→date mapping (e.g. agent teams in v2.1.32) unconfirmed. Press coverage (InfoQ etc.) not used.
- Effort-level outcome claims in [D-model] have no published eval table on that page; the "Spending your effort" blog post was not read.
- Code Review / Ultrareview models and agent counts are not disclosed.
- E-harness and E-longrun results were not measured on Claude Code's built-in orchestration features.

### 7.3 Codex and Cursor (from codex-cursor.md)

- All vendor-blog numbers: OAI-HE (~1M LoC, ~1,500 PRs, 3.5 PRs/engineer/day, "1/10 of the time"), Cursor (1M+ LoC, ~1,000 commits/hour, 10M tool calls, 25×), OAI-AR-BLOG (200×, 99.1%, recall 90.3%/99.3%), CX-RULES (98% vs 58.3%). Cursor's linked repositories not opened.
- Cursor long-running merge rate: text says only "comparable"; chart values not read.
- Testimonials in CU-LRA (52 h, 151k-line PR, "five in parallel", "Codex 5.3") are third-party self-reports.
- Model names in Codex docs (`gpt-6.2-sol`, `gpt-6-luna`, GPT-6 Astra) and Cursor docs (`gpt-5.6-sol`, `claude-opus-5`, `composer-2.5`) appear only on those pages.
- Stop-hook forced continuation: Codex only paraphrased; Cursor `followup_message` / `loop_limit` from a paraphrase of a truncated page.
- Cursor release notes 2026-08-31…10-12 (incl. "Long-running mode removed from the web", "Coordinators can switch a worker's model") from a paraphrase of a truncated page; contradicts the 2026-02-12 announcement. Current status of long-running mode unconfirmed.
- Cursor subagent model-choice bug: forum only (https://forum.cursor.com/t/subagent-model-choice-not-respected/163645, 2026-06-19…08-03); the replying account's staff status not confirmed; "deny in `subagentStart` doesn't work" is a user report.
- Codex: nesting-limit keys, AGENTS.md keys (`project_doc_max_bytes` etc.), Managed configuration section, Codex cloud tasks and "Inside the Codex sandbox" not read verbatim.
- Cursor: "PR Routing & Approval" (https://cursor.com/docs/approval-agents) and full `environment.json` schema not read.
- No docs page of either vendor shows a date; retrieval date only. Codex docs are served from `learn.chatgpt.com` (302 from developers.openai.com); permanence of old URLs unknown.
- Contradiction inside Cursor: CU-SCALE "pushing to the same branch" vs CU-SELF "their own copy of the repo"; possibly different stages, not clarified.

### 7.4 Devin, Factory, OpenHands (from devin-factory-openhands.md)

- Devin release notes, back half (model summary): child sessions carry a parent summary (2026-09-25); SWE-2 effort levels (2026-09-21); model names (2026-09-23); Devin Review findings not posted immediately (2026-09-30); ACU-only session sizes (2026-07-15) [DV-L].
- Devin Review, back half (model summary): autoapprover rubric, approval counting as one review, "Shadow mode", check not blocking unless required in branch rules [DV-G].
- Whether Devin CLI lifecycle hooks apply to cloud/managed sessions [DV-K].
- What `fusion` routes to; what `swe-2-*` modes are; parent→child inheritance of `devin_mode`, repos, knowledge, secrets. Meaning of `bypass_approval` [DV-I].
- Cognition "2 bugs per PR / ~58% severe" and "~8x": no method [DV-F].
- Factory: all cost/quality numbers are vendor self-reports from one mission or median stats [F-1, F-2, F-4]; model table in F-1 disagrees with example IDs in F-5/F-9; hooks-page tail model-summarized [F-7]; F-3 troubleshooting bodies not visible; code-validation hook guide not read; per-feature schema of `features.json` not stated.
- OpenHands: arXiv paper figures from a model summary (condenser "up to 2×", SWE-Bench Verified 64.6% → 72.8%, system errors 78.0 → 30.0 per 1k, crash recovery "under 20 ms" vs 32.1 ms) [O-11]; CAID numbers from the blog, not arXiv:2603.21489 [O-8]; critic numbers from the blog, not arXiv:2603.03800 [O-9]; "layer two" verifier post not found; default `subagent_type` disagrees between docs (`"default"`) and source (`"general-purpose"`, newer); workflow and `ask_oracle` tools read only in source 1.63.1, documentation/default enablement in hosted product unverified.

### 7.5 Amp, Hermes, Gas Town, Gas City (from amp-hermes-gastown.md)

- Gas Town authorship (Steve Yegge) and his blog posts: seen only in search results; third-party write-ups not used.
- Gas Town model-eval results (Discussion #1542, Issue #1545 on github.com/steveyegge/gastown): not read; whether Sonnet/Haiku matched Opus on patrol roles is unknown.
- Gas Town per-step model routing in production: design doc "In Progress".
- Gas City `quality-judge` / `mol-ac-quality-gate` behaviour: role description only. docs.gascity.com pages not read.
- Amp Plugin API: only ~40k of ~100k characters read verbatim; further events/returns (`error` return, "Jev" switch) from a model summary.
- Amp AGENTS.md reaching subagents: ambiguous sentence.
- Amp Puck orchestration: page not read.
- Amp Oracle cost/quality: only qualitative 2025 statements; "GPT-5 Oracle" post not read. Deprecated mode names `smart`/`deep`/`rush` from a model summary.
- Hermes "async subagents" and "model and profile routing" announcements: secondary press only.
- Hermes "large majority of tokens" in subagents: no number. One-shot "benchmark trajectories": benchmark not identified. Kanban per-task model override flag names not checked against code.
- "Rule of five" (Jeffrey Emanuel): attribution and effectiveness only in the formula description.
- Gas Town "Scale comfortably to 20-30 agents": README claim, no measurement.

### 7.6 From the Hermes research (2026-11-22), not confirmed by our group files

- Every claim listed in §6.4 (Devin Fusion and Adaptive figures, Gas Town `witness-at-team-lead.md` quotes, Cursor Bugbot/router/approval-agent details, Codex best-practices brief fields and config keys, OpenHands software-factory setup, Amp evals and Ship flow, Devin playbook fields and size limits, Factory hierarchical settings and Workstreams, Hermes `output_schema` correction turn). Source: the Hermes report, which itself rests ~100 of its claims on a subagent's report without exact-phrase checks.
- Amp Oracle "never edits files": quoted in our group file, not found by Hermes's spot-check (§6.2). Treat as disputed.
- Devin Review commit status as a required check: model-summarized in our file, stated by Hermes; corroborated, not verbatim-confirmed.
- Hermes's dates are read dates (2026-11-22) for nearly every claim; publication dates mostly absent.

---

## Source index

Dates: publication date where the page shows one; otherwise "n.d." = no date on page, retrieved 2026-11-24. Full quotes are in the group files.

### Anthropic / Claude Code (one source)

| Key | URL | Date |
|---|---|---|
| D-agents | https://code.claude.com/docs/en/agents.md | n.d. |
| D-sub | https://code.claude.com/docs/en/sub-agents.md | n.d. |
| D-teams | https://code.claude.com/docs/en/agent-teams.md | n.d. |
| D-wf | https://code.claude.com/docs/en/workflows.md | n.d. |
| D-proj | https://code.claude.com/docs/en/claude-projects.md | n.d. |
| D-hooks | https://code.claude.com/docs/en/hooks.md | n.d. |
| D-model | https://code.claude.com/docs/en/model-config.md | n.d. |
| D-costs | https://code.claude.com/docs/en/costs.md | n.d. |
| D-bp | https://code.claude.com/docs/en/best-practices.md | n.d. |
| D-goal | https://code.claude.com/docs/en/goal.md | n.d. |
| D-perm | https://code.claude.com/docs/en/permission-modes.md | n.d. |
| D-wt | https://code.claude.com/docs/en/worktrees.md | n.d. |
| E-research | https://www.anthropic.com/engineering/multi-agent-research-system | 2025-06-13 |
| E-longrun | https://www.anthropic.com/engineering/effective-harnesses-for-long-running-agents | 2025-11-26 |
| E-compiler | https://www.anthropic.com/engineering/building-c-compiler | 2026-02-05 |
| E-harness | https://www.anthropic.com/engineering/harness-design-long-running-apps | 2026-03-24 |

### OpenAI (one source)

| Key | URL | Date |
|---|---|---|
| OAI-HE | https://openai.com/index/harness-engineering/ | 2026-02-11 |
| OAI-SAFE | https://openai.com/index/running-codex-safely/ | 2026-05-08 |
| OAI-AR-BLOG | https://alignment.openai.com/auto-review | 2026-04-30 |
| CX-SUB | https://developers.openai.com/codex/subagents.md (→ learn.chatgpt.com/docs/agent-configuration/subagents.md) | n.d. |
| CX-CFG | https://developers.openai.com/codex/config-advanced.md | n.d. |
| CX-HOOKS | https://developers.openai.com/codex/hooks.md | n.d. |
| CX-SEC | https://developers.openai.com/codex/agent-approvals-security.md | n.d. |
| CX-AR | https://developers.openai.com/codex/concepts/sandboxing/auto-review.md | n.d. |
| CX-GH | https://developers.openai.com/codex/integrations/github.md | n.d. |
| CX-RULES | https://developers.openai.com/blog/custom-code-review-rules-for-codex.md | n.d. |

### Cursor (one source)

| Key | URL | Date |
|---|---|---|
| CU-SCALE | https://cursor.com/blog/scaling-agents | 2026-01-14 |
| CU-SELF | https://cursor.com/blog/self-driving-codebases | 2026-02-05 |
| CU-LRA | https://cursor.com/blog/long-running-agents | 2026-02-12 |
| CU-RN | https://cursor.com/docs/release-notes/cloud-agents.md | per-entry dates |
| CU-SUB | https://cursor.com/docs/subagents.md | n.d. |
| CU-HOOKS | https://cursor.com/docs/hooks.md | n.d. |
| CU-CLOUD | https://cursor.com/docs/cloud-agents | n.d. |
| CU-SETUP | https://cursor.com/docs/cloud-agent/setup.md | n.d. |

### Cognition / Devin (one source; keys renamed from D-* in the group file)

| Key | URL | Date |
|---|---|---|
| DV-A | https://docs.devin.ai/work-with-devin/advanced-capabilities.md | n.d. |
| DV-B | https://docs.devin.ai/work-with-devin/dynamic-workflows.md | n.d. |
| DV-D | https://cognition.com/blog/devin-can-now-manage-devins | 2026-03-19 |
| DV-E | https://cognition.com/blog/dont-build-multi-agents | 2025-06-12 |
| DV-F | https://cognition.com/blog/multi-agents-working | 2026-04-22 |
| DV-G | https://docs.devin.ai/work-with-devin/devin-review.md | n.d. |
| DV-I | https://docs.devin.ai/api-reference/v3/sessions/post-organizations-sessions.md | n.d. |
| DV-J | https://docs.devin.ai/sdk/guides/launch-and-structured-output.md | n.d. |
| DV-K | https://docs.devin.ai/cli/extensibility/hooks/lifecycle-hooks | n.d. |
| DV-L | https://docs.devin.ai/release-notes/overview.md | per-entry dates |

### Factory (one source)

| Key | URL | Date |
|---|---|---|
| F-1 | https://factory.com/news/missions | 2026-02-26 (modified 2026-11-20) |
| F-2 | https://factory.com/news/missions-architecture | 2026-04-10 (modified 2026-11-20) |
| F-3 | https://docs.factory.com/missions/overview | n.d. |
| F-4 | https://docs.factory.com/missions/planning | n.d. |
| F-5 | https://docs.factory.com/missions/reference.md | n.d. |
| F-6 | https://docs.factory.com/harness/subagents.md | n.d. |
| F-7 | https://docs.factory.com/harness/hooks.md | n.d. |
| F-8 | https://docs.factory.com/autonomy-and-safety/auto-run.md | n.d. |
| F-9 | https://docs.factory.com/droid-exec/overview.md | n.d. |
| F-11 | https://docs.factory.com/autonomy-and-safety/specification-mode.md | n.d. |
| F-13 | https://docs.factory.com/automations/code-review-ci.md | n.d. |

### OpenHands (one source)

| Key | URL | Date |
|---|---|---|
| O-1 | https://docs.openhands.dev/sdk/guides/task-tool-set.md | n.d. |
| O-3 | https://docs.openhands.dev/sdk/guides/agent-file-based.md | n.d. |
| O-4 | https://docs.openhands.dev/sdk/guides/security.md | n.d. |
| O-5 | https://docs.openhands.dev/sdk/arch/security.md | n.d. |
| O-6 | https://docs.openhands.dev/openhands/usage/cli/critic.md | n.d. |
| O-7 | https://openhands.dev/blog/automating-massive-refactors-with-parallel-agents | 2025-10-09 |
| O-8 | https://openhands.dev/blog/asynchronous-software-engineering-agents | 2026-04-27 |
| O-9 | https://openhands.dev/blog/20260305-learning-to-verify-ai-generated-code | 2026-03-05 |
| O-10 | https://www.openhands.dev/blog/20251218-cobol-to-java-refactoring | 2025-12-18 |
| O-11 | https://arxiv.org/html/2511.03690v2 | 2026-04-22 (v2) |
| O-S | `openhands-tools` / `openhands-sdk` 1.63.1, https://pypi.org/project/openhands-tools/1.63.1/ | upload 2026-11-20 |

### Amp (one source; page "modified" dates)

| Key | URL | Date |
|---|---|---|
| AMP-SUB | https://ampcode.com/docs/models-and-subagents | 2026-11-12 |
| AMP-TOOLS | https://ampcode.com/docs/tools | 2026-11-05 |
| AMP-MS | https://ampcode.com/docs/model-selector | 2026-11-23 |
| AMP-PLUG | https://ampcode.com/docs/customize/plugins | 2026-11-20 |
| AMP-EXEC | https://ampcode.com/docs/cli/execute-mode | 2026-11-14 |
| AMP-AGENTS | https://ampcode.com/docs/customize/agents-md | 2026-11-13 |
| AMP-THR | https://ampcode.com/docs/threads | 2026-11-17 |
| AMP-AM | https://ampcode.com/docs/enterprise/allowed-models | 2026-10-30 |
| AMP-OR | https://ampcode.com/news/oracle | 2025-07-04 |

### Hermes Agent (one source; repo snapshot `8fc037444731`, 2026-11-23)

Prefix: `https://github.com/NousResearch/hermes-agent/blob/8fc0374447313e276f6b9a2764bfc750190c966a/`

| Key | Path |
|---|---|
| HA-DEL | `website/docs/user-guide/features/delegation.md` |
| HA-KAN | `website/docs/user-guide/features/kanban.md` |
| HA-SEC | `website/docs/user-guide/security.md` |

### Gas Town + Gas City (one source)

Gas Town prefix (snapshot `94cc82289d2e`, 2026-11-12): `https://github.com/gastownhall/gastown/blob/94cc82289d2ead275a62e1db4ef1d4ada4a1f98e/`

| Key | Path |
|---|---|
| GT-README | `README.md` |
| GT-POLECAT | `internal/formula/formulas/mol-polecat-work.formula.toml` |
| GT-REF | `internal/formula/formulas/mol-refinery-patrol.formula.toml` |
| GT-PLANREV | `internal/formula/formulas/mol-plan-review.formula.toml` |
| GT-I2P | `internal/formula/formulas/mol-idea-to-plan.formula.toml` |
| GT-TIER | `internal/config/cost_tier.go` |
| GT-GUARD | `internal/cmd/tap_guard.go`, `internal/cmd/tap_guard_dangerous.go` |
| GT-STOP | `internal/cmd/tap_polecat_stop.go` |
| GT-HOOKS | `docs/HOOKS.md` |
| GT-ESC | `docs/design/escalation.md` |
| GT-MAM | `docs/design/model-aware-molecules.md` |
| GT-PROVIDER | `docs/agent-provider-integration.md` |
| GT-PROP | `docs/concepts/propulsion-principle.md` |
| GT-EVAL | `gt-model-eval/README.md` |

Gas City prefix (snapshot `9285cfb3ed95`, 2026-11-24): `https://github.com/gastownhall/gascity/blob/9285cfb3ed95f20bb4dea3ec085b4f36ff6b3a6c/`; packs prefix (snapshot `44b9db7168f6`, 2026-11-20): `https://github.com/gastownhall/gascity-packs/blob/44b9db7168f6e983d5b6798164724f405d105a4b/`

| Key | Path |
|---|---|
| GC-UF | gascity: `docs/guides/understanding-formulas.md` |
| GC-CA | gascity: `docs/guides/configuring-an-agent.md` |
| GCP-BUILD | packs: `gascity/formulas/build-base.formula.toml` |
| GCP-PLAN | packs: `gascity/formulas/planning-base.formula.toml` |
| GCP-PUB | packs: `gascity/formulas/publish.formula.toml` |
| GCP-ROLES | packs: `gascity/roles/agents/*/agent.toml` |
| GCP-SCHEMA | packs: `gascity/schemas/build/*.v1.yaml` |
