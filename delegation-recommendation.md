# Delegation in Claude Code: a recommendation for the hook, the skill and the brief

Date: 2026-11-24. For: a solo developer, Claude Code (parent session → child sessions in worktrees through a session manager + in-process subagents), Django/Celery/PostgreSQL, PRs to dev, CI on every PR, the full loop and light loop skills.

Basis: [synthesis.md](synthesis.md) and the four group files of this project (the source keys `D-*`, `CX-*`, `CU-*`, `DV-*`, `F-*`, `O-*`, `AMP-*`, `HA-*`, `GT-*`, `GC*` come from there; URLs and dates are in their index). New in this file, checked today against primary sources: the current Claude Code docs on models, hooks and skills; Devin Fusion; the Cursor post on swarm economics; the Gas Town design doc on the Witness; Cursor Bugbot; Codex best practices (partly); three systems beyond the list (Anthropic advisor, Aider architect/editor, Kiro specs). The index of new keys is at the end.

**Changes of 2026-11-24, second version.** Sections 4–6 were rewritten to match your decisions and the real skills. Fixed: the package reviewer is launched by the lead, not by the executor; only the lead critiques the plan; hooks live in the managed settings, not in the project settings; the light loop `/dev` includes review; there are your own measurements for review and fact checking. Added: two executor modes, a package of inputs for the reviewer, a check of the existing hooks on five child sessions, messaging, the subscription, the learning loop. Later the same day: the model hook is installed; two model measurements (4.2); section 6.3 was rewritten for installation into the repository, shared memory and three levels of applying changes.

Rules of the file: vendor numbers stay vendor numbers; one company = one source (all Anthropic docs and blogs = one source); what I did not confirm verbatim went to the "Not verified" section. The mark **[engineering judgement]** = my own engineering decision, not from a source.

---

## 0. In short

1. **The model is set explicitly on every launch, and a hook checks this, not the brief.** In all systems a child inherits the parent's model by default (Claude Code, Codex, Cursor, Amp, Hermes, OpenHands, Factory) [D-sub, CX-SUB, CU-SUB, AMP-SUB, HA-DEL, O-S, F-6]. Your failure no. 1 is exactly this default. The cure is a `PreToolUse` hook on `Agent` and on the command that launches a child session, plus the fallback `CLAUDE_CODE_SUBAGENT_MODEL` / `ANTHROPIC_DEFAULT_MODEL`.
2. **Every stage has one owner, written in the brief.** Failure no. 3 (double critique and review) happens when no owner is named. The rule: the lead critiques the plan, once, before launch; a fresh reviewer, launched by the lead, reviews the package; after integration, `dev-review-gate` checks the shared branch once. Review per task plus a check of the combined result exists in Gas Town [GT-POLECAT, GT-REF] and Factory [F-2].
3. **The brief names the methodology, the report attests it, the Stop hook checks it.** Failure no. 2 is cured by the `Methodology:` field in the brief (block when absent) and by a list of stages with status and evidence in the report (completion is blocked when a stage is skipped without a reason).
4. **The planner is expensive, the executors are cheaper, the reviewer is fresh.** This is now backed by measurements that were not in the synthesis: Cursor (SQLite in Rust, 2026-07-20) — mixes of models gave "similar quality", and the cost ranged from $1,339 (Opus 4.8 planner + Composer 2.5 executors) to $10,565 (GPT-5.5 everywhere) [CU-SWARM]; Cognition Fusion — $1.35 / 63.1 against Opus 5 medium $3.51 / 63.6 [DV-FUS]; Anthropic advisor — Sonnet + Opus advisor +2.7 pp on SWE-bench Multilingual at −11.9% cost [A-ADV]. All three are vendor-reported, but independent of each other.
5. **The parent accepts the result by the report and by a script re-running the checks, not by reading the code.** Only what the report marks as a deviation, a new decision or a residual risk needs to be read.

---

## 1. How it works now and where it breaks

```mermaid
flowchart LR
  P[Parent] -->|Agent tool / session manager<br/>no model, no methodology| C[Child]
  C -->|inherits the parent's model| M1[the most expensive model]
  C -->|brief without a methodology| M2[stages skipped]
  P -.->|plan critique?| X1{who?}
  C -.->|plan critique?| X1
  P -.->|final review?| X2{who?}
  C -.->|final review?| X2
  X1 --> D1[twice or never]
  X2 --> D1
```

The Claude Code mechanics that explain this (docs, n.d., retrieved 2026-11-24):

- The order of choosing a subagent's model: the `model` parameter of the call → the `model` field in the agent definition → `CLAUDE_CODE_SUBAGENT_MODEL` → the parent's model [D-sub]. The built-in `general-purpose` and `claude` have no model of their own and follow this order, that is, without an explicit value they take the parent's model [D-sub].
- `CLAUDE_CODE_SUBAGENT_MODEL` alone does not change the model of the built-in Explore and Plan; it is forced on all of them only with `CLAUDE_CODE_SUBAGENT_MODEL_FORCE=1`, and then both `model` in the definitions and the call parameter are ignored [D-sub]. This is too coarse for role-based routing **[engineering judgement]**.
- A family alias (`opus`) for a subagent whose parent is of the same family gives **the parent's version**; only a full ID sets another version [D-sub].
- Effort: the `effort` field in the definition or the `effort` parameter of the call (v2.1.292+); without them, the effort of the parent/skill, then `CLAUDE_CODE_SUBAGENT_EFFORT`; `CLAUDE_CODE_EFFORT_LEVEL` overrides everything [D-sub]. The default for Opus 5.5 / Sonnet 5.5 / Haiku 5.5 / Fable 5.2 is `medium` [D-model].
- A separate child session (not a subagent) takes its model by the session order: `--model` → `ANTHROPIC_MODEL` → `model` in settings → the organization default → `ANTHROPIC_DEFAULT_MODEL` [D-model]. `claude --agent <name>` starts a session with the model and tool restrictions of that agent [D-sub].
- Fable is a separate top class, "for your hardest and longest-running tasks", and is not the default on any plan [D-model].

---

## 2. Comparison table (items 1–7)

The rows for the ten systems from the list are condensed from [synthesis.md §2](synthesis.md#2-comparison-table-items-17) (the full cells with quotes are there); new facts from this run are in **bold**. The last five rows are systems beyond the list or new mechanisms.

| System | 1 Roles | 2 Model routing | 3 Brief and context | 4 Plan stage | 5 Verification | 6 Human | 7 Enforcement |
|---|---|---|---|---|---|---|---|
| **Claude Code** (subagents, teams, workflows, Projects) | The main session / lead / script / coordinator plans and integrates; subagents, teammates, workflow agents execute [D-sub, D-teams, D-wf, D-proj] | Call > definition > env > parent; **`_FORCE` for all at once; a family alias = the parent's version; `resolvedModel` in PostToolUse** [D-sub, D-hooks]; docs: "Sonnet handles most coding tasks well", Haiku for simple subagents [D-costs] | Their own prompt + CLAUDE.md, no history; **`omitClaudeMd` for agents that get everything from the brief; `SubagentHandback` for the report** [D-sub, D-hooks]; `schema` in workflows [D-wf] | Plan mode / the Plan subagent; teammates' plans are auto-approved by default [D-teams]; a workflow can "draft a plan from several angles" [D-wf] | A reviewer subagent, `/code-review`, the `/goal` evaluator, Stop/TaskCompleted hooks, verify stages [D-bp, D-goal, D-wf] | A child is launched without approval; the user merges [D-perm, D-proj] | **`PreToolUse` on `Agent` sees `prompt`, `description`, `subagent_type`, `model` and can `deny` or `updatedInput`; `SubagentStart` does not block but injects context; `SubagentStop` `decision:block` sends the child back to work; a limit of 8 continuations in a row; a hook timeout does not block without `onFailure:"block"`** [D-hooks] |
| **OpenAI Codex** | Main thread + `worker`/`explorer`/custom; agent-to-agent review inside OpenAI [CX-SUB, OAI-HE] | Inherits the model **and** the effort [CX-SUB] | **Goal / Context / Constraints / Done when** (best practices, only through a model's paraphrase) [CX-BP]; AGENTS.md as a table of contents [OAI-HE] | **Plan mode for complex tasks, PLANS.md for multi-step ones** [CX-BP]; critique is not described | PR review only P0/P1, does not replace tests [CX-GH] | Sandbox + approval policy; auto-review judges permission requests [CX-AR] | 14 hooks; `requirements.toml` [CX-HOOKS, OAI-SAFE] |
| **Cursor** | **Swarm 2026-07: planners on the "smartest models", executors on "faster and less expensive", a neutral conflict-resolver agent, a reconciler, "review lenses"** [CU-SWARM]; earlier the judge and the integrator were removed [CU-SELF] | `model: inherit` for subagents [CU-SUB]; **swarm: Opus 4.8 / Fable 5 planner + Composer 2.5 executors** [CU-SWARM] | The planner "collapsed the ambiguity into a detailed, explicit instruction"; two subtrees must not decide the same question [CU-SWARM] | Long-running: a human approves the plan [CU-LRA]; in the swarm the planners make the decisions [CU-SWARM] | **A hidden test suite the swarm did not know about; "decorrelated lenses stack"; people manually checked for "cheating and shortcuts"** [CU-SWARM]; **Bugbot sets `neutral` by default and does not block a merge by itself** [CU-BUG] | Plan + spend limit, then no human [CU-LRA] | Hooks are fail-open by default [CU-HOOKS] |
| **Devin** | Managed Devins: a coordinator + children in their own VMs; **Fusion: the lead (frontier) plans, reads the minimum, "delegate and monitor", keeps the plan, the reading of ambiguities and the final review for itself; the sidekick executes, runs the build and tests** [DV-A, DV-FUS, DV-FUSD] | `devin_mode` per session [DV-I]; **Fusion default: lead Opus 5.5 Medium, sidekick SWE-2 Medium; classifiers switch the model at compaction** [DV-FUSD, DV-FUS] | Only `prompt` is required; structured output by JSON Schema [DV-I, DV-J]; **the lead and the sidekick have their own cached contexts** [DV-FUS] | The workflow script = the plan; runs are auto-approved [DV-B] | Devin Review; "until it passes three times in a row" [DV-G, DV-B] | No human by default; a human merges [DV-A] | `structured_output_required` (true by default) [DV-I] |
| **Factory** | An orchestrator, a worker per feature, validators that do not fix [F-2] | Model and effort set separately for the orchestrator / worker / validator; the validator from another vendor [F-5, F-1] | `validation-contract.md`, `features.json` [F-2] | The validation contract **before** the features; a human approves the plan [F-2, F-3] | Validation at every milestone [F-2] | Once the plan is approved, autonomous [F-3] | 9 hooks, `permissionRules` block [F-7, F-8] |
| **OpenHands** | The Task tool synchronously; the `workflow` tool; CAID manager + engineers [O-S, O-8] | A copy of the parent's LLM if `model` is not set [O-S] | The `TaskOutcome` enum [O-S] | The planning preset writes PLAN.md with a testing section [O-S] | A critic model, AUC 0.58–0.69 (vendor) [O-9] | Confirmation policy [O-4] | Security analyzers do not block [O-4] |
| **Amp** | The main agent + Task subagents + Oracle [AMP-SUB] | Subagents on the same model and effort [AMP-SUB] | Only the main agent's instructions [AMP-SUB] | No gate [AMP-TOOLS] | Review on explicit request [AMP-OR] | No approvals by default [AMP-TOOLS] | `tool.call` plugins [AMP-PLUG] |
| **Hermes Agent** | `delegate_task`, the Kanban orchestrator, `/review` [HA-DEL, HA-KAN] | Inheritance; "frontier planner, inexpensive workers" [HA-DEL] | `goal` + `context`, a fixed summary template [HA-DEL] | No mandatory critique [HA-KAN] | PR completion contract on the exact head [HA-KAN] | `approvals.mode` [HA-SEC] | Structural limits on children, depth 1 [HA-DEL] |
| **Gas Town** | Mayor, Polecats, Refinery, Witness [GT-README] | `economy` keeps Opus on the workers [GT-TIER]; **design doc (not implemented): Sonnet for polecats, Opus only for the Witness, the motive is "~7x per teammate"** [GT-WIT] | A bead + a formula through hooks [GT-PROP] | `mol-plan-review` is optional [GT-PLANREV] | A polecat's self-review + Refinery gates on the combined stack [GT-POLECAT, GT-REF] | Auto-merge through the Refinery [GT-REF] | PreToolUse guards [GT-GUARD]; **"Witness doesn't implement" through CLAUDE.md was violated: "Agents can and do violate this under pressure"** [GT-WIT] |
| **Gas City** | The formula's stages are tied to roles, the orchestrator is an engine, not an agent [GC-UF] | `option_defaults` per agent; Claude's default is `effort = max` [GC-CA] | Artifacts with schemas between stages [GCP-SCHEMA] | `plan-review` before `decompose` [GCP-BUILD] | "done when your script says so" [GC-UF] | Interactive mode by default [GCP-BUILD] | The formula compiler, schemas [GC-UF] |
| **Anthropic advisor tool** (outside the list) | A cheap executor drives the whole task, an expensive advisor answers with a plan, a correction or a stop signal; the advisor does not call tools [A-ADV] | An Opus advisor + a Sonnet/Haiku executor; the executor decides when to call [A-ADV] | The advisor sees the shared context [A-ADV] | The plan comes at the executor's request [A-ADV] | — | — | The API tool `advisor_20260301` [A-ADV] |
| **Aider architect/editor** (outside the list) | The Architect describes the solution, the Editor turns it into edits [AID] | Different models per role; the best pair o1-preview + o1-mini/DeepSeek 85.0% against o1-preview alone 79.7% [AID] | The architect's solution in full | The architect is the plan | An edit benchmark | — | — |
| **Kiro specs** (outside the list) | The agent drives the spec through phases, tasks are executed in waves [KIRO] | — | Three files: `requirements.md` (or `bugfix.md`), `design.md`, `tasks.md` [KIRO] | Requirements → Design → Tasks (or Design-first); a Review button on the documents; "Quick Spec" goes "without approval gates" [KIRO] | Not described [KIRO] | Review of the phases | Waves: "tasks within a wave execute concurrently" [KIRO] |

Why these three are outside the list: advisor and Aider are the only **measurements** of role-based routing on code that I found; Kiro is the most explicit artifact stage of a plan (the spec as files before the tasks). None of them does "better" than the systems on the list as a whole; individual mechanisms are taken.

### Item 8: failures reported by the authors themselves (new to the table in synthesis §5)

| Failure | Who reports it |
|---|---|
| The prompt rule "the coordinator does not write code" is violated under pressure | Gas Town [GT-WIT]; Claude Code teams [D-teams] |
| Split-brain: two planners decide one question differently | Cursor [CU-SWARM] |
| Delegating judgement: "When the judgment is the deliverable, delegating it backfires" | Cognition [DV-FUS] |
| Prompt rules "keep notes / document decisions" entrenched errors | Cursor [CU-SWARM] |
| A model sensitive to emphasised wording went into "runaway spirals" | Cursor (GPT-5.6 Sol) [CU-SWARM] |
| A review bot's status does not block although it is "required" | Cursor Bugbot `neutral` [CU-BUG] |
| The hook did not fire: a timeout without `onFailure:"block"` lets the call through | Claude Code [D-hooks] |
| Switching the model mid-session = a cache miss | Cognition [DV-FUS]; Amp [AMP-MS] |

---

## 3. Design rules (each has ≥ 2 independent sources)

**R1. Model and effort are set explicitly on every launch; the default "same as the parent" is forbidden mechanically.**
Inheritance by default: Anthropic [D-sub], OpenAI (model and effort) [CX-SUB], Cursor [CU-SUB], Amp [AMP-SUB], Hermes [HA-DEL], OpenHands [O-S]. Role fields in config: Factory [F-5], Gas Town [GT-TIER], Cognition [DV-I]. The Hermes router refuses what cannot be routed instead of a "silent switch" [HA-DEL].

**R2. The expensive model goes where the decision is; the cheap one goes where the execution follows an already resolved ambiguity.**
Cursor: the planner is a small share of tokens, ~2/3 of the cost, the quality of the mixes is "similar" [CU-SWARM]. Cognition: the lead keeps the plan, the reading and the final review; Fusion $1.35 against $3.51 at 63.1 against 63.6 [DV-FUS]. Anthropic: an Opus lead + Sonnet workers [E-research], advisor +2.7 pp and −11.9% [A-ADV]. Aider: a strong architect + a weak editor beats solo [AID].
Counter-argument: Gas Town `economy` keeps Opus on the workers [GT-TIER]; Cognition: quality is capped by the "primary" [DV-F]. Condition of applicability: the executor gets a **resolved** ambiguity ("collapsed the ambiguity" [CU-SWARM]). If the brief is vague, the cheap executor breaks.

**R3. Every stage has one owner, named before launch.**
Cursor: "no two delegated subtrees decide the same question" [CU-SWARM]. Hermes: every card carries all the decisions it depends on [HA-KAN]. Gas Town: a polecat self-reviews its task, the Refinery gates only the combined stack [GT-POLECAT, GT-REF]. Gas City: stages are tied to roles, the engine decides the order [GC-UF].

**R4. Plan critique comes before code and from whoever owns the plan; a human approves the plan, not every step.**
Factory: the validation contract before the features, human approval [F-2, F-3]. Cursor long-running: the agent waits for plan approval [CU-LRA]. Gas City: `plan-review` before `decompose` [GCP-BUILD]. Kiro: requirements/design before tasks [KIRO]. Cognition: the plan stays with the lead [DV-FUS]. Codex: Plan mode for complex tasks [CX-BP, secondary].

**R5. "Done" is decided by a script or a fresh agent, not by the executor.**
Gas City "done when your script says so" [GC-UF]; Hermes PR completion contract [HA-KAN]; Factory "worse at objectively evaluating its own work" [F-2]; Cognition: review is better without the shared context [DV-F]; Anthropic: self-assessment praises itself [E-harness]; Cursor: a hidden suite and a manual check for "cheating" [CU-SWARM].

**R6. What must be executed is a hook or config; a prompt is only for judgement. Check fail-open.**
Anthropic: a CLAUDE.md line that gets ignored "belongs in a hook" [D-bp]; Gas Town: a CLAUDE.md rule was violated "under pressure" [GT-WIT]; OpenAI: "promote the rule into code" [OAI-HE]; Cursor: "Constraints are more effective than instructions" [CU-SELF]. Fail-open: the Claude Code hook timeout [D-hooks], Cursor hooks [CU-HOOKS], Bugbot `neutral` [CU-BUG].

**R7. Handoff through artifacts with a schema, not through a retelling.**
Cognition `structured_output_required` [DV-I]; OpenHands `TaskOutcome` [O-S]; Gas City artifact schemas [GCP-SCHEMA]; Kiro's three spec files [KIRO]; Anthropic: JSON is more reliable than Markdown [E-longrun].

**R8. Parallel writers are isolated and few; conflict zones belong to one owner.**
Cursor: 70,000+ conflicts in the old harness against <1,000 in the new one after the decomposition changed [CU-SWARM]; Cognition: writers share a VM only on non-overlapping paths [DV-B]; Factory: "Serial execution with targeted parallelization" [F-1]; CAID: without a worktree quality drops [O-8].

---

## 4. The recommended setup

The section was rewritten on 2026-11-24 to match your decisions of that day and the real skills. The sources of decisions are marked like this: **[decision 2026-11-24]** — you said it in this session; **[your note]** — a note in the work project's memory; **[your measurement]** — your recorded benchmark; **[live 2026-11-24]** — checked by a run in this session.

### 4.0 Two layers and two modes

**The setup is split into a global layer and a project layer, and the executor works in one of two modes.**

| Layer | What is in it | Where it lives |
|---|---|---|
| Global | The "model is set" check, the brief and report format, the `delegate` skill, the `ultra-dev` and `/dev` loops, the `plan-review-gate` and `dev-review-gate` gates | `~/.claude/` and the source of the managed settings |
| Project | The executor agent with a pinned model, the check commands, the live smoke skill, the deploy command, the standard for the reviewer | The project's `.claude/` |

Hooks from the project's `.claude/settings.json` do not run: the managed settings have `allowManagedHooksOnly: true` **[live 2026-11-24]**. A hook for one repository is attached in the same place, through a wrapper that checks the git directory.

| Mode | When | Working tree | Who commits |
|---|---|---|---|
| Child session | The part passes the divisibility criteria from 4.8, the work is long or runs in parallel with another | Its own worktree, its own branch | The executor, to its own branch |
| Named subagent | The work is in one area of code, fast edit cycles are needed | The lead's tree | The lead |

There is one commit rule: whoever has their own working tree commits. Gas Town [GT-POLECAT], Hermes [HA-KAN] and Cursor [CU-SELF] work this way; the ban on committing in your note of 2026-10-19 applies to subagents in the lead's tree. The push to dev, the PR and the merge always belong to the lead.

### 4.1 Flow with stage owners

```mermaid
flowchart TD
  T[Ticket] --> P0[Lead: delegate or not, 4.8]
  P0 -->|no| SELF[Lead does it: ultra-dev or /dev]
  P0 -->|yes| P1[Lead: spec, decisions, split into packages]
  P1 --> PC{Plan critique needed?<br/>2+ executors, migrations, contracts}
  PC -->|yes| CR[plan-review-gate, once, by the lead]
  PC -->|no| B
  CR --> B[The delegate skill writes brief.md]
  B --> H1{{Hook: model, methodology, owners}}
  H1 -->|refuse| B
  H1 -->|ok| C[Executor: session in a worktree<br/>or a named subagent]
  C --> W[Executor stages:<br/>implementation, completeness, gate]
  W --> REP[report.json]
  REP --> H2{{Stop hook: schema, stages, checks}}
  H2 -->|block| C
  H2 -->|ok| A[Lead: acceptance by script<br/>and reading the judgement fields]
  A --> RV[Lead launches a fresh package reviewer, 4.5]
  RV -->|findings| C
  RV -->|clean| I[Package integration]
  I --> G[dev-review-gate on the shared branch, once]
  G --> S[Live smoke]
  S --> PR[PR to dev, CI, merge on your word]
```

Owners by stage of your loops:

| `ultra-dev` stage | Owner when delegating |
|---|---|
| 0. Spec | Lead |
| 1. Critique: `plan-review-gate` | Lead, once, before launch |
| 1. Critique: three checks of the spec against the code | Executor; corrections go into the report as deviations **[engineering judgement]** |
| 2. Implementation | Executor |
| 3. Completeness | Executor |
| 4. Gate: tests, linter, API schema, warnings | Executor |
| 5. Package review | Lead launches a fresh reviewer **[decision 2026-11-24]** |
| 5. `dev-review-gate` | Lead, on the shared branch after integration |
| 6. Fixes | The same executor |
| 7. Live smoke | Lead after integration; the executor only if the brief assigned it |

For `/dev`: the plan (phase 0) belongs to the lead, phases 1-3 (implementation, tests, simplification and lint) to the executor, the review (phase 4) to the lead, and the report (phase 5) replaces `report.json`. The condition for skipping the package reviewer comes from `/dev` itself: `review_depth: balanced` and a diff under 100 lines.

With one executor, the package review and `dev-review-gate` look at the same diff. One is left: `dev-review-gate`.

### 4.2 Model per role

**The model is chosen by task class, not by whether it is a session or a subagent; `opus` stays only where it is measurably better than `sonnet`** **[decision 2026-11-24]**. One such class was found: plan critique in a large working repository. On three cheap scenarios and on plans of small projects, the models do not differ.

Measurement of 2026-11-24, `claude-bench`, 5 runs per cell, run through `claude -p`:

| Scenario | `haiku` | `sonnet` | `opus` | Cost per run: sonnet / opus |
|---|---|---|---|---|
| Review with empty tests | 5/5 | 5/5 | 5/5 | $0.15 / $0.33 |
| Fact check | 5/5 | 5/5 | 5/5 | $0.14 / $0.31 |
| Bug fix with a test | 5/5 | 5/5 | 5/5 | $0.15 / $0.30 |

What follows: the gap on review from the measurement of 2026-09-10 (opus 5/5, sonnet 3/5) did not reproduce on Sonnet 5.5. The scenarios are small and all three models hit the ceiling, so the measurement does not show that `opus` is needed nowhere. It shows that on these three classes there is nothing to pay double for.

Measurement of plan critics, 2026-11-24, on the seeded corpus of the gate measurement: 6 plans, 17 seeded defects, two passes per model, two judges on Opus 5.5, arms coded. The rule was written before the runs: `opus` keeps the role at a difference of 3 or more defects out of 17.

| | `sonnet` | `opus` |
|---|---|---|
| Raised out of 17, judge 1 (passes 1 and 2) | 9 and 10 | 10 and 10 |
| Raised out of 17, judge 2 | 10 and 11 | 10 and 10 |
| Cost of 12 passes at list price | $8.57 | $35.52 |
| Time per pass | 48 s | 142 s |

**By the rule there is no difference on plans of small projects.** Both judges give a difference of less than one defect. The models find partly different things: in two passes, two defects were found by only one of them, and five were found by neither.

A second measurement the same day, on 8 real plans of a work project (a large Django monorepo), with the code read as of the time of the plan. Reference: 11 objections that the gate confirmed at the time and that the labelling model accepted as valid. The threshold was written before the runs: 3 of 11.

| | `sonnet` | `opus` |
|---|---|---|
| Known problems out of 11, judge 1 (passes 1 and 2) | 6 and 9 | 11 and 11 |
| Known problems out of 11, judge 2 | 5 and 8 | 11 and 11 |
| New objections valid by both judges | 133 of 226, 59% | 163 of 203, 80% |
| New objections false by both judges | 63, 28% | 14, 7% |
| Tool calls per critic | 8.8 | 21.3 |
| Cost of 16 passes at list price | $12.90 | $60.86 |

**On work plans `opus` keeps the critic role:** the difference is 3.5 and 4.5 against a threshold of 3, and `sonnet` has four times as many false objections by share. This is the first task class where your measurement showed an advantage for `opus`. What separates the models is not the task type itself but the amount of code that must be read to check the plan.

A caveat that tilts the result in favour of `opus`: the known problems were once found by critics on `opus` (visible from the records in 7 plans out of 8), and the new objections were also rated by judges on `opus`. The share of false objections depends on this less than the count of known problems does. Live checks (Docker, stand, database) were forbidden; the `sonnet` misses are concentrated in two plans out of eight. Both measurements took about 19 million tokens.

What the measurement does not show: whether the `sonnet` objections are valid (it makes half as many checks); 106 of 120 critics hit the cap of 4 objections, so what was found may be limited by the cap and not by the model; an agent seeded the defects; live checks were forbidden to the critics; the triage agent from the gate was not run on `sonnet`.

Not measured and needs its own corpus: code review on seeded diffs (7 diffs exist, there is no "reviewers only" script), concurrency (races from the work project's lab), migrations, the completeness check. Until these are measured, the rows below marked **[before measurement]** keep `opus` out of caution, not on data.

The run cost for `haiku` in the result file is about $0.01. That is 15 times lower than `sonnet` and looks understated; which model the alias served cannot be checked from the results.

Vendor numbers in the table were obtained on other models; the ratios carry over with caution.

| Role | Model / effort | Basis |
|---|---|---|
| Lead: spec, split, acceptance, integration | `opus`, `high` | The decision is the result, the token share is small [CU-SWARM, DV-FUS] |
| Plan critics, large working repository | `opus` | Second measurement 2026-11-24: 11 of 11 known problems against 5-9 for `sonnet`, false objections 7% against 28% |
| Plan critics, small project | `sonnet` is acceptable: no worse on seeded plans and four times cheaper; `plan-review-gate` pins `opus` for all, there is no per-project switch | First measurement 2026-11-24 |
| Executor, one app | `sonnet`, `medium` | [your note 2026-09-29]; Fusion $1.35/63.1 against Opus 5 medium $3.51/63.6 [DV-FUS] |
| Executor: several apps, data migrations, Celery, concurrency | `opus`, `medium` **[before measurement]** | [GT-TIER], [DV-F]; no data of our own |
| Retry after a `sonnet` failure | `opus`, `high` | **[engineering judgement]** |
| Mechanics: renames, lint, typos, running checks | `haiku`, `low` | **[decision 2026-11-24]**: Haiku 4.5 had the problem of ritual code |
| Code search | built-in `Explore` or `haiku` | [D-costs] |
| Fact check | `sonnet`; `haiku` is acceptable | Measurements of 2026-09-10 and 2026-11-24: all models 5/5 |
| Package reviewer | `opus`, no record **[before measurement]** | The 2026-09-10 measurement gave a gap, the 2026-11-24 measurement did not reproduce it; a run on seeded diffs will decide |
| Reviewers and checkers in `dev-review-gate` | As pinned in the workflow and in the agents | Your agent definitions |
| `fable` | Manual only, with a justification in the brief | On Max it has a separate weekly limit, may be charged against credits [D-model, Anthropic support]; ×3 the price for +1.3 points [DV-FUS] |

Haiku 5.5 passed all three scenarios 5/5. It has not been tested on tasks larger than one function.

Not worth doing: switching the model in a live session (cache miss [DV-FUS, AMP-MS]); `CLAUDE_CODE_SUBAGENT_MODEL_FORCE` (turns off routing by role [D-sub]).

### 4.3 Brief template

The brief lives in the file `.horde/tasks/<ID>/brief.md`. The launch message holds only the task id, a neutral verb and the path. The wording matters: the critique hooks read this message, not the file (4.6).

The commands in `Done when` are filled in by the project layer. The example below is generic.

```markdown
# Task <ID>: <one-line objective>
Ticket: <board link>     Lead session: <name>     Base: dev @ <sha>

## Run config            <!-- hook-checked -->
Mode: session | subagent
Methodology: ultra-dev | dev | research | review
Model: sonnet | opus | haiku          Effort: low | medium | high
Model-justification: <required for opus+high or fable>
Isolation: worktree <path>, branch task/<ID> | lead's tree
Commit: own branch | none (lead commits)
Budget: <max turns>; at the cap stop and report partial state
Not your job: plan critique, package review, dev-review-gate, PR, merge

## Stage owners          <!-- hook-checked; one owner per stage -->
Spec:               lead (below)
Plan critique:      lead-done (do not repeat) | none
Spec-vs-code check: executor
Implement:          executor
Completeness:       executor
Gate:               executor
Package review:     lead (fresh reviewer) | none (one executor: dev-review-gate only)
Fix rounds:         executor (same one)
Live smoke:         lead after integration | executor (command below)

## Objective
<What must be true when done. 1-3 sentences, not steps.>

## Decisions already made (do not revisit; if one is wrong, stop and report)
- ...

## Scope
Write: <paths>
Read-only: ...
Migrations: allowed in <app> only | forbidden
Shared files (settings, root urls, core): forbidden - list needed changes in the report
Out of scope: pre-existing failures elsewhere

## Done when            <!-- commands come from the project profile -->
- <project test command for the touched app>
- <project migration check>
- <project lint command on changed files>
- Behaviour: <e.g. POST /api/x returns 201 and enqueues task y>

## If blocked
Stop and report what is missing. Do not mock, substitute or guess.

## Context
<only what the executor cannot find itself: links, prior reports, error text>
```

### 4.4 Report template

**The report stays in JSON and carries three things: stage attestation, check commands with a commit, and the fields that need the lead's judgement.** The fields are collected from OpenHands [O-S], Hermes [HA-KAN], Cursor [CU-SELF], Gas City [GCP-SCHEMA].

```json
{
  "task_id": "BILL-142",
  "status": "success | partial_success | blocked | failed",
  "mode": "session",
  "methodology": "ultra-dev",
  "model_used": "claude-sonnet-5-5", "effort": "medium",
  "branch": "task/BILL-142", "head_sha": "abc123",
  "summary": "2-4 sentences",
  "stages": [
    {"name": "spec_vs_code",  "status": "done", "evidence": "2 amendments, see deviations"},
    {"name": "implement",     "status": "done"},
    {"name": "completeness",  "status": "done", "evidence": "every spec item mapped to code, call site and test"},
    {"name": "gate",          "status": "done"},
    {"name": "smoke",         "status": "skipped", "reason": "owner: lead after integration"}
  ],
  "done_when": [
    {"check": "<test command>", "result": "pass", "evidence": "57 passed", "sha": "abc123"}
  ],
  "changed_files": ["apps/billing/models.py"],
  "migrations": ["billing.0042_invoice_flag"],
  "decisions_made": ["Chose select_for_update over F() because ..."],
  "deviations": [],
  "shared_file_requests": [],
  "out_of_scope_failures": [],
  "residual_risk": "No test for concurrent webhook retries",
  "reading_list": ["apps/billing/services.py", "docs/specs/<spec>.md"],
  "lessons": ["Brief did not say which serializer is the read one"]
}
```

In subagent mode `branch` and `head_sha` are empty, and the checks are tied to the lead's tree. The executor does not write the stages the lead owns (plan critique, package review) into the report.

`reading_list` is the list of files for the reviewer (4.5). `lessons` is input for the learning loop (6.3).

The lead's acceptance:

```mermaid
flowchart TD
  R[report.json] --> S{Schema valid,<br/>executor stages present}
  S -->|no| BACK[Return to the executor]
  S -->|yes| RR{Done-when checks<br/>are in the run ledger?}
  RR -->|no| BACK
  RR -->|yes| J[Lead reads decisions,<br/>deviations, residual risk]
  J --> RV[Fresh package reviewer]
  RV -->|blocking findings| BACK
  RV -->|clean| INT[Integration and dev-review-gate]
```

### 4.5 Package for the reviewer

**The reviewer gets a clean context and an exact list of what to check: four inputs instead of a retelling.** The scheme is taken from the Elephant-Goldfish Model [EGM]: there the reviewer gets a document, a standard, a reading list and a fixed role, with no conversation history.

| Input | What it is | Author |
|---|---|---|
| Target | The package diff and `brief.md` | Executor and lead |
| Claims | Three report fields: `decisions_made`, `deviations`, `residual_risk`, marked "check" | Executor |
| Reading list | `reading_list` from the report plus files the lead added | Both |
| Standard | The project's criteria file: what counts as a defect in this project | Project |

The executor influences what the reviewer reads, and does not influence the criteria. A decision the executor did not write into the report, the reviewer will see only in the diff.

Rules taken from the same source [EGM]:

- The reviewer is new for every package, with no history and no writing to files. This matches your note of 2026-10-19.
- A reviewer that crashed or did not return a report is recorded as "did not run". It is not "zero findings". `dev-review-gate` already has such a field: `unreviewed`.
- A finding the lead disputed with evidence is not raised again by the next round. A finding that was fixed and came back is reopened.
- A round is clean when there are no unsettled blocking and substantive findings. Minor remarks do not block.

Limits of the example: EGM reviews project documents before code, not diffs. Its reviewers have `model: inherit`, which is failure #1 if installed without editing. EGM reviewers run without the project's CLAUDE.md (`omitClaudeMd: true`); whether to carry this over depends on whether the project standard is complete **[engineering judgement]**.

### 4.6 Hooks: what to install, what already exists, what to defer

**The first step installs two checks and fixes two existing hooks; the rest is deferred until a failure repeats.** Mechanics per [D-hooks]: `PreToolUse` rejects a call with a reason; `updatedInput` replaces the input; blocking hooks need `onFailure: "block"`, otherwise a timeout lets the call through.

| # | Trigger | What it checks | Status |
|---|---|---|---|
| H1 | Before `Agent` | The model is set or pinned in the type definition; `fable` only with a justification | Installed 2026-11-24 |
| H3 | Before `agent-deck launch` | `-model` is present; `-effort` for claude and codex. The brief path is checked by H2 | Installed 2026-11-24 |
| H2 | Before `Agent` for the executor types from the profile and before launching a session into its own working copy | The brief exists; a `Methodology` is chosen; `Stage owners` and `Done when` are present; no unchosen options are left in the launch settings and the owners | Installed 2026-11-24 |
| H7 | When an executor stops | Report schema; a stage is done or skipped with a reason | Step 3 |
| H12 | After `Bash` in an executor | Writes the check-run ledger; H7 compares the report against it | Step 3, together with H7 |
| H5 | Before `Edit` and `Write` in an executor | The path is within `Scope: Write`; migrations per the brief | Deferred until the first conflict; see below on permissions |
| H6 | Before `Bash` | Push to dev, force push, DB reset | Partly exists: your hooks on push and on the test DB name |
| H4 | Before launching `plan-review-gate` and the reviewer | The stage was already done by another owner | Deferred: the owners in the brief can remove the duplicate without it |
| H8 | When an executor stops | Quick checks: linter, tests | Covered: `dev-review-gate` refuses to work without green tests and smoke |
| H10 | Before creating a PR | All reports accepted | Covered by the project's ship command and `dev-review-gate` |
| H9 | After `Agent` | Writes the actual model to the log | Deferred until the sonnet and opus comparison on your tickets |
| H11 | When a subagent starts | Injects the methodology text | Deferred |

H1 and H3 are one script, `guard-agent-model.py`. It adds nothing: it lets through a call whose model is set or pinned in the type definition, and rejects the rest with a hint by task class. `Explore`, `Plan` and `general-purpose` inherit the parent's model [D-sub], so without a model they are rejected. Checked on a fresh child session **[live 2026-11-24]**: a call without a model and a launch without `-model` were rejected, a type with a pinned model passed. Step 2 was checked the same way: a launch into a working copy without a brief was rejected, with a brief it passed; the child in the working copy got a pointer line to `HORDE.md`; on a message with the words "plan", "recommend" no critique hook fired. The hook does not see agents started by a workflow, nor a direct `claude -p`.

Fallback net: `CLAUDE_CODE_SUBAGENT_MODEL=sonnet` in the settings. The built-in `Explore` and `Plan` do not obey it [D-sub].

**Child sessions start with permission prompts skipped.** A launch through `agent-deck launch` returned `skip_permissions: true` **[live 2026-11-24]**. In a child session the hooks are the only barrier, so H5 and H6 matter more for the "session" mode than they looked.

#### Check of the existing hooks on child sessions

Five child sessions on `sonnet`/`low`, launched through `agent-deck launch`, 2026-11-24. Each case was run once.

| Hook | Hypothesis | What happened | Conclusion |
|---|---|---|---|
| Plan critique reminder (on an incoming message) | The child runs `plan-review-gate` again | Fired on the message "plan the rollout…" in both runs. The child did not run the gate: neither with owners in the brief nor without | Not confirmed on a small task. The reminder still lands in the child's context |
| Critique gate (on stop) | The child runs an extra check | Fired on a research brief with the word "recommend" in both runs. Without owners the child launched a fact-check agent. With the entry "fact check: lead" it refused and spent one extra turn | Confirmed: this is the source of unrequested checks |
| Review reminder on uncommitted edits (project) | The child runs `/review` | The text was written to the transcript, no new turn started. On the next message the child did not run the review | Not confirmed |

On eight samples of launch messages the critique reminder fired on four: "design the…", "plan the…", and two Russian phrases meaning "implementation plan…" and "architectural decision for…". The neutral "add…", its Russian equivalent and the brief title do not trigger it.

What follows from this:

- Both critique hooks get one condition: a message with the `[agent-deck from:` envelope came from the lead session, the critique is on its side, the hook skips **[engineering judgement]**.
- Until that fix, the launch message is written with a neutral verb, and the brief assigns the owner of fact checking.
- The project's review reminder does not need to be touched.

Limits of the check: the tasks were a few lines long, one model, one run. On a large task the child may react to the reminder differently.

### 4.7 Messaging

**The transport already exists, there is nothing to build.** The brief and the report are passed by file path.

| Mechanism | State | Used for |
|---|---|---|
| `ListAgents` + `SendMessage` between sessions | Works without setup, including sessions in tmux [D-xs] | Lead and child sessions |
| `SendMessage` to a named subagent | Works; the agent teams flag is on for you **[live 2026-11-24]** | Fix rounds with the same executor |
| `agent-deck`: send, inbox, completion line | Works **[live 2026-11-24]** | The "executor finished" signal |

The A2A protocol is not mentioned in the Claude Code docs; another tool is connected as an MCP server [D-agents]. Members of an agent team have no worktree isolation [D-teams], so parallel writes go through child sessions.

### 4.8 What stays a judgement call in the `delegate` skill

**Only a part that is complete, finished and verifiable on its own can be delegated.** The first three criteria are yours **[decision 2026-11-24]**, four are added.

| Criterion | Check |
|---|---|
| Completeness | The part covers a whole spec item, not half of it |
| Finishedness | After the part, the system is in a working state |
| Verifiability | The part has a readiness check that runs without the other parts |
| No shared decision | Two parts do not need to decide the same question the same way; otherwise the lead decides before the split [CU-SWARM] |
| No shared files | Different files and different migration chains [DV-B, F-1] |
| The brief does not retell a neighbour | The part is described without explaining another one **[engineering judgement]** |
| Fix rounds with the same executor | The executor lives until its package is accepted [your note 2026-10-19] |

If even one criterion fails, the work goes to one executor as a whole.

The rest of the skill's judgement: the choice of mode and methodology, the model from table 4.2, whether plan critique is needed, the content of "Decisions already made", reading the judgement fields in the report, triage of the reviewer's findings, the moment to ask you.

### 4.9 Subscription

**The whole scheme runs on a subscription; what limits it is spend, not permissibility.** You sign in through claude.ai, on the Max 20x plan **[live 2026-11-24]**.

Subagents [D-costs], workflows [D-wf], extra sessions and non-interactive `claude -p` [Anthropic support] count toward the shared limit. Paid beyond the plan are fast mode, `/code-review ultra` after three runs and, on some plans, `fable`. The `--bare` flag requires an API key.

Delegation multiplies tokens by 4–15 times by vendor estimates [synthesis R8]. Executors on `sonnet` and `haiku` are the condition under which the scheme fits in the weekly limit.

---

## 5. Answers to the five questions

**1. Who critiques the plan?** The lead, once, before the executors start, through `plan-review-gate`. The executor does not critique the plan; it checks the spec against the code and writes corrections into the report. The sources do the same: plan critique or approval sits with the coordinator, in Gas City [GCP-BUILD], Gas Town [GT-PLANREV], Factory and Cursor [F-3, CU-LRA], and Cognition [DV-FUS]. The earlier variant "the executor launches the critique" is dropped: it disagreed with how your gate works and with the Hermes version.

**2. Which model for which role?** By task class, table 4.2. `opus` stays where it is measurably better than `sonnet`; the measurements of 2026-11-24 found one such class, plan critique in a large working repository. The reviewer and the executor of hard tasks keep `opus` until a measurement on a seeded corpus. `haiku` is allowed for mechanical work.

**3. What must the report contain?** The schema from 4.4. The report attests the executor's stages, gives the check commands with their commit, and separately lists what needs judgement: decisions, deviations, requests for shared files, residual risk. Two new fields: the reading list for the reviewer and the lessons for the learning loop.

**4. What does the script enforce, and what stays an instruction?** The script: model and effort at launch, the presence of the methodology and the owners in the brief, the report schema, the match of checks against the run ledger. The instruction: everything from 4.8. The hook checks the form of a stage, not its quality; a fresh reviewer and `dev-review-gate` catch quality. Basis: [D-bp], [GT-WIT], [OAI-HE], [CU-SELF].

**5. When is delegating the wrong choice?** When the work fails the criteria of 4.8, and in four more cases. The result is a judgement: "When the judgment is the deliverable, delegating it backfires" [DV-FUS]. The brief costs more than the task: a fresh executor reads the repository again [HA-DEL]. Debugging where the next step depends on the previous output [E-research]. A dialogue with you is needed: the executor cannot ask [HA-DEL].

---

## 6. How this fits your skills

### 6.1 What changes in the existing setup

| What | Now | Change |
|---|---|---|
| `ultra-dev` | All stages in the main loop; the parallel variant only with your consent | One rule: the executor skips a stage whose owner in the brief is "lead" |
| `/dev` | Phase 1 goes to the project's executor agent; review in phase 4 | When delegating, phase 4 stays with the lead |
| `plan-review-gate` | Runs on a hook reminder and from `ultra-dev` | No change; only the lead runs it |
| `dev-review-gate` | Refuses to work without green tests, smoke and a branch in the working directory | No change; once, on the shared branch |
| Two critique hooks | Fire on a message from the lead session (4.6) | A skip condition for the `agent-deck` envelope |
| The project's executor agent | Exists, `sonnet`, turn limit | No change |
| Reviewer agents | Exist, pinned to `opus` | No change; input package per 4.5 |

Checked by reading the files on 2026-11-24. The earlier version of this section described the loops from general words and disagreed with them in six places: the light loop was taken as a loop without review, critique and review were taken as single agents, and the hooks were placed in the project settings.

### 6.2 What is new

```mermaid
flowchart LR
  subgraph delegate [new skill delegate]
    D1[Delegate or not: 4.8] --> D2[Mode, methodology, model]
    D2 --> D3[Stage owners]
    D3 --> D4[brief.md from the project profile]
  end
  D4 --> EX[Executor: ultra-dev or /dev<br/>without the lead's stages]
  EX --> REP[report.json]
  REP --> ACC[Acceptance by script]
  ACC --> RV[Package reviewer: 4.5]
  RV --> GATE[dev-review-gate]
  REP -. lessons .-> LOOP[Learning loop: 6.3]
```

New: the `delegate` skill, the brief template and the report schema, the acceptance script, a standard file for the reviewer in the project, hooks H1-H3 and H7 with a ledger. Order: H1 and H3, then the brief with H2 and the change to the two critique hooks, then the report with H7, then a trial on two or three tickets.

### 6.3 Installation, shared memory and the learning loop

The section was rewritten on 2026-11-24 after your decisions and an independent critique of the design (`plan-review-gate`, verdict "rework", 14 objections, all accepted). The installation model is old GSD: files in the working repository, without its weight. The loop model is Hermes [HA-README, analysis of the local copy].

**Your decisions that the section rests on [decision 2026-11-24]:**
- The loop applies changes by itself; you confirm only what is important.
- You edit the global `CLAUDE.md`, and rarely; horde does not write to it. What is shared between projects needs a separate place.
- There are no numeric caps on size. What limits it is measurable: the volume of text loaded into every session, the total hook latency, duplication of Claude Code's own features.

#### Layout

| What | Where | How it reaches the session |
|---|---|---|
| The meta-instruction `HORDE.md`, the project profile, briefs and reports | `.horde/` in the main copy of the repository; excluded from git through the local `.git/info/exclude` | A hook at session start inserts one pointer line. Hooks and skills find the directory through the common git directory, so working copies need no links |
| Memory shared between projects | `~/.claude/rules/horde/`, a separate git repository | Claude Code's built-in rules mechanism; a rule with a `paths` field loads only when working with matching files [D-mem] |
| Project memory | The project's existing Claude Code memory | As now; horde does not write to it, so there is no second author next to engram |
| Hooks | The managed settings repository | Through `claude-policy`; they act only where `.horde/` exists |
| Inbox from the loop: late handover, question of the day, digest | `.horde/inbox/` | A hook shows it at session start and at the next request |

The installation does not touch the project's `CLAUDE.md` or its `.gitignore`. Links through `@path` are not used: they load in full, and a link outside the project needs confirmation in every working copy [D-mem]; by the critic's check, no such confirmation has been given in any of your 146 projects and working copies.

#### The loop

```mermaid
flowchart TD
  S[Session] -->|hook on stop, compaction, end:<br/>threshold on tool calls or a correction from you| Q[horde queue]
  R[report.json: lessons] --> Q
  F[Reviewer findings] --> Q
  Q --> W[Background analysis, sonnet, with an environment marker:<br/>all hooks stay silent on it]
  W --> H[Handover → inbox and session log]
  W --> A[Automatic: edits to unmarked skills,<br/>rules into shared memory, lessons log]
  W --> I[Important → inbox, one question at most once a day]
  A --> G[A git commit for every change, undo by number]
```

What applies by itself: the handover, the lessons log, edits to steps and notes in skills, rules in shared memory. The order of skill edits comes from Hermes: first the loaded skill, then a more general one, then a new file, and only then a new skill.

What waits for you: hooks and permissions, deletion or full rewrite, anything about secrets, git and rollout, the model table, a conflict with a recorded decision.

Safeguards instead of your signature:
- **Check before writing:** the header format; shared memory has no project names, ticket numbers or paths; no retelling of a one-off task, environment failures or claims that "X is broken".
- **Protected skills:** horde's own skills, plugin skills and those you pinned are not edited by the loop. It keeps a list of the skills it created and may remove only those.
- **Undo:** writing is allowed only where git exists; one author at a time, through a lock file.
- **Probation:** an edit that was rolled back, or that your next correction contradicts, is removed and counted.

What to tune by: the share of rollbacks, a repeat of the same correction from you, the age of the oldest unanswered question, the daily cost of the analysis.

#### Conditions for switching on the automatic tier

Written down before the build; we will set the thresholds together:
1. The background analysis does not queue itself and does not create its own session logs: checked by a test that turns red if the environment marker is removed.
2. Session A ends and session B starts a few seconds later: B receives A's handover.
3. The shared memory check rejects a note with a work project's name.
4. A cost measurement on saved transcripts and a daily cap on the number of analyses.
5. A replay on past sessions with a known `/retro` outcome: the loop's proposals are compared with what you accepted then. Transcripts live 32 days, so the sample is copied in advance.

#### What changes in the existing setup

- `/retro` and `/handover` remain the same commands; there are no new skills with these names. `/retro` becomes "process the queue now"; its requirement to confirm every edit is replaced by the three tiers.
- You change the line about the manual routine at the end of a session in the global `CLAUDE.md` yourself, when the loop works.
- engram stays separate: it keeps its own queue and its own notes.

#### What is not done

Search over past sessions (it overlaps with engram, and transcripts live 32 days) and a separate user model.

#### What GSD taught

The old `get-shit-done` (archived, v1.42.3) kept its working routine in a short `CLAUDE.md` block and got by with 12 hooks. Its successor `gsd-core` grew to 42 hook files and 253 thousand lines of core, mostly from supporting 14 environments and a capability layer, and only after that introduced a minimal profile [GSD]. Hence three rules for horde: the working routine in a short text, everything beyond the core off by default, block only where a mistake is invisible or irreversible. For every part it is recorded which built-in Claude Code feature will replace it; when such a feature appears, the part is deleted.

---

## 7. Comparison with the Hermes version (harness_delegation_2026-11-24.md)

Roman sent the same research, done in Hermes Agent. This is a secondary source: Hermes itself writes that today it re-checked 10 URLs by exact phrase, and the rest is a reading from 2026-11-22.

**Agrees:** an opus parent that does not write code; sonnet executors; an explicit model at launch, not in the prompt; a stage-owner matrix as the cure for duplicates; a JSON report with status, commands, criteria and deviations; `PreToolUse` on `Agent` and on a `Bash` launch, `SubagentStop` with exit 2; the Gas Town rule about CLAUDE.md, broken "under pressure"; Bugbot `neutral`; Devin Fusion 63.1/$1.35 against 63.6/$3.51.

**Differs, and what I did about it:**

| Point | Hermes | Here | Conclusion |
|---|---|---|---|
| Who critiques the child's plan | The child writes `plan.md` and waits; the parent launches a fresh critic; the child may not run a critique | The plan owner, through a fresh critic; for a plan inside a task, the child launches the critic | Hermes's argument is right: a critic launched by the author gets a prompt in the author's wording. But its variant needs the child to pause and the parent to be active (in separate sessions, a round-trip through the session manager). No system does "the child writes the plan, the parent critiques it": in Gas Town, Gas City and Factory the coordinator writes the plan and critiques or approves it. **Decision 2026-11-24:** only the lead critiques the plan, before launch, through `plan-review-gate`; the executor checks the spec against the code and writes corrections into the report. This is closer to the Hermes variant, without pausing the executor |
| Final review | Parent only, once on the merged diff; the child may not | A fresh reviewer per package, launched by the lead, + `dev-review-gate` on the shared branch | Changed 2026-11-24: the per-task review stays, and the lead launches it (4.5). A per-task review exists in Hermes Kanban (a review lane per card), Factory (validators per milestone), Cursor (lenses on the worker's output), Devin (each tests its own work); Gas Town checks the merged stack, but with gates, not an LLM review. Reviewing a large merged diff dilutes attention, and what is found goes to children who have already finished. With a single child the two reviews coincide: keep one |
| Executor effort, full loop | `sonnet/high` | `sonnet/medium` | Nobody has data; `medium` is the models' default [D-model]. A question for an A/B on your tickets |
| Fact-check | `haiku/low` | `sonnet/medium` | No data. A fact-check against docs is reading with a risk of missing something, so I keep sonnet **[engineering judgement]** |
| Model hook | Rewrite through `updatedInput`, reject only an unknown type | Reject | **Took the hybrid** (§4.5 after the table): fill in what can be derived unambiguously, reject the rest |
| Proof that tests really ran | A ledger from `PostToolUse` on `Bash`, checked against the report | The parent re-runs the checks | **Took the ledger** as H12; kept the re-run for integration |
| Brief | `BUDGET`, an explicit "not your job" list | None | **Added** `Budget` (→ `maxTurns` [D-sub]) and `Not your job` to the §4.3 template |
| Brief "rendered by a hook" | Yes | Filled in by the `delegate` skill | Equivalent; rendering by a skill is easier to debug **[engineering judgement]** |

**Factual errors in the Hermes version (checked today):**
- "7× not found, I drop the number": it exists, but on the costs page, not agent-teams: "Agent teams use approximately 7x more tokens than standard sessions when teammates run in plan mode" [D-costs]. Hermes looked on the wrong page.
- "Gas City is only a design document, not released": the `gastownhall/gascity` repository and the packs were read in the group file at commits `9285cfb` and `44b9db7` [GC-UF, GCP-*]. Hermes read only the gastown repository.
- "Hosted Claude review never approves or blocks": incomplete. The docs: "By itself, a review doesn't approve or block … Its result counts toward approvals in a repository whose Claude Approvals policy file uses it" [D-CR].

**Only in Hermes, not checked by me** (in "Not verified" as secondary): Codex "93.7% fewer tokens" on the cheap decile [CX7 in Hermes]; the Cognition annual review on ambiguous requirements [DV16]; Cursor cloud-agent-lessons on silent quality loss without an environment [CU3]; Factory hierarchical settings; Amp Rush 2.0 and "ask the oracle to plan, criticize, or review"; OpenHands software factory with a reviewer token without push.

---

## 8. Not verified

- **The Hermes Agent report** at the path `/mnt/user-data/uploads/hearth/269d8272…md` was not found in this session; only its analysis from [synthesis.md §6](synthesis.md) was used. Its claims not confirmed here stay in synthesis §7.6.
- **Devin Fusion** [DV-FUS, DV-FUSD]: read through a web-fetch agent; the pages were not on the pre-approved list, so only short quotes are verbatim and the rest is the agent's paraphrase. The blog title now reads "60% Lower Cost" with a note that it was 35% at publication; search still shows the old title "35%". The table figures (cost/score) were extracted by the agent from a chart, and it marked the layout as ambiguous. The Spanish version of the docs recommends "Fable 5.1 + SWE-2", the English one defaults to Opus 5.5 Medium + SWE-2 Medium; the blog reports a pause of Fable 5 from 2026-06-12. The non-Fable figures reflect "many rounds of tuning" of the harness. "88% merged PRs" has no comparison base. The FrontierCode 1.1 Extended benchmark is their own; I did not read the method.
- **Cursor swarm** [CU-SWARM]: one experiment on one task (SQLite in Rust), solo runs of Opus 4.8 and Fable 5 judged "only informally"; "similar quality" is the author's estimate. The "15× cheaper" figure from third-party retellings is not in the article (the agent computed $10,565/$1,339 ≈ 7.9×). Read through a web-fetch agent.
- **Anthropic advisor** [A-ADV]: vendor figures on Sonnet 4.6 / Haiku 4.5 / Opus 4.6, not on the current models; the Haiku figures are on BrowseComp, not on code. Read by me directly.
- **Aider** [AID]: 2024, the models are outdated, the benchmark is code editing, not agent work. Through a web-fetch agent.
- **Codex best practices** [CX-BP]: could not be read verbatim, all of it is a model's paraphrase; the model names from it (GPT-6.2 Sol / Astra, GPT-6 Luna) are not checked. The Goal/Context/Constraints/Done when structure matches the Hermes report, but both are indirect readings.
- **Kiro** [KIRO]: that approval of every phase is mandatory is not stated directly; this is an inference from "Quick Spec … without approval gates". Task verification is not described.
- **Cursor Bugbot** [CU-BUG]: the exact name of the fail-on-unresolved setting is not given on the page.
- **Gas Town Witness** [GT-WIT]: the document is marked "Future architecture — NOT YET IMPLEMENTED"; the quote "Agents can and do violate this under pressure" is the author's claim without data.
- **Claude Code**: whether `PreToolUse` on `Agent` sees the call's `effort` parameter: it is not in the Agent field table (only `prompt`, `description`, `subagent_type`, `model`) [D-hooks]; H1 checks effort only through the brief text until this is confirmed. The version numbers (v2.1.257, .271, .292) are taken from the docs without dates. The `isolation` field in the Agent input is also not stated.
- **The sonnet/opus boundary for the executor** and all points marked **[engineering judgement]** are not from sources.
- **Models by task class** (4.2): the 2026-11-24 measurements cover three small scenarios of 5 runs each and plan critics on two corpora (17 seeded defects; 11 known problems of working plans, found in their time by critics on `opus`); review on seeded diffs, concurrency, migrations and completeness are not measured.
- **The hook check on child sessions** (4.6): five sessions, one run each, tasks of a few lines, one model.
- **Subscription** (4.9): which models are available on which plan and how cloud sessions are counted was not found in the documentation. The terms say nothing about unattended automation.
- **EGM** [EGM]: the README, the architecture document, one skill and one role were read; I did not read the other skills.
- **The horde layout** (6.3): not checked live whether rules from the `~/.claude/rules/horde/` subdirectory load in a working copy, in a non-interactive run and in a subagent. The design critique was done once; the corrected version was not critiqued again.
- **GSD** [GSD]: who is behind `gsd-core` and what "compromised" means in its notes, the sources do not say; the line count may include tests and third-party code.
- **engram**: the curation queue is not processed, per your decision. The compatibility of your skills with agentskills.io is not checked.
- All token/cost figures are vendor figures, none reproduced.

---

## New source index

Keys from synthesis.md are in its [index](synthesis.md#source-index). Below are the ones new in this file. "n.d." = no date on the page, retrieved 2026-11-24.

| Key | URL | Date | How read |
|---|---|---|---|
| D-sub (re-checked) | https://code.claude.com/docs/en/sub-agents.md | n.d. | directly |
| D-hooks (re-checked) | https://code.claude.com/docs/en/hooks.md | n.d. | directly |
| D-model (re-checked) | https://code.claude.com/docs/en/model-config.md | n.d. | directly |
| D-costs (re-checked) | https://code.claude.com/docs/en/costs.md | n.d. | directly |
| D-skills | https://code.claude.com/docs/en/skills.md | n.d. | directly (`model`, `effort`, `context: fork`, `agent`) |
| D-CR | https://code.claude.com/docs/en/code-review.md | n.d. | directly |
| D-wf (re-checked) | https://code.claude.com/docs/en/workflows.md | n.d. | directly |
| A-ADV | https://claude.com/blog/the-advisor-strategy | 2026-04-09 | directly |
| DV-FUS | https://cognition.com/blog/devin-fusion | 2026-06-29 (data updated 2026-08-07) | web-fetch agent, partly paraphrase |
| DV-FUSD | https://docs.devin.ai/cli/fusion.md (+ /es/) | n.d. | web-fetch agent |
| CU-SWARM | https://cursor.com/blog/agent-swarm-model-economics | 2026-07-20 | web-fetch agent, quotes verbatim |
| CU-BUG | https://cursor.com/docs/bugbot | n.d. (mentions 2026-10-22) | web-fetch agent, quotes verbatim |
| CX-BP | https://developers.openai.com/codex/learn/best-practices → learn.chatgpt.com/guides/best-practices | n.d. | model paraphrase only |
| GT-WIT | https://github.com/gastownhall/gastown/blob/94cc82289d2ead275a62e1db4ef1d4ada4a1f98e/docs/design/witness-at-team-lead.md | HEAD snapshot 94cc822 | directly (raw) |
| AID | https://aider.chat/2024/09/26/architect.html | 2024-09-26 | web-fetch agent |
| KIRO | https://kiro.dev/docs/specs/ ; https://kiro.dev/docs/specs/feature-specs/ | updated 2026-11-12 and 2026-08-04 | web-fetch agent |
| EGM | https://github.com/google/elephant-goldfish-model (README, docs/designs/architecture.md, skills/egm-review-loop/SKILL.md) | repository updated 2026-11-23; architecture document 2026-06-06 | directly through the GitHub API |
| HA-README | Hermes Agent README and the loop code, local copy | snapshot 9be292f1e, 2026-07-01 | README directly; code through an agent that gave files and lines |
| D-mem | https://code.claude.com/docs/en/memory.md | n.d. | docs agent, quotes |
| GSD | https://github.com/gsd-build/get-shit-done (archive, v1.42.3 of 2026-05-16); https://github.com/open-gsd/gsd-core (v1.23.0 of 2026-11-23); two local installs | metadata 2026-11-24 | metadata directly through the GitHub API; comparison through an agent, count from the local installs |
| D-xs | https://code.claude.com/docs/en/cross-session-messaging.md | n.d. | docs agent, quotes |
| D-agents, D-teams (re-checked) | https://code.claude.com/docs/en/agents.md ; https://code.claude.com/docs/en/agent-teams.md | n.d. | docs agent, quotes |
| Anthropic support | https://support.claude.com/en/articles/15036540 ; https://support.claude.com/en/articles/11145838 | the first updated 2026-06-15 | docs agent, quotes |
