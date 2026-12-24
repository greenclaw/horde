export const meta = {
  name: 'plan-review-gate',
  description: 'Critique a plan, design or conclusion: independent critics, one lens each, then one triage agent merges duplicates, checks each objection with a quote and ranks the true ones; the report shows the top 5 (rest under more). Full: five plan lenses. quick: objective + facts (+ method for measurements)',
  whenToUse: 'ultra-dev stage 1 (spec before code); before recommending a design or creating an epic / ticket set; mode quick for a design / architecture decision about to be given in chat (plain facts → Agent fact-check instead; the critique-gate Stop hook asks for one of them)',
  phases: [
    { title: 'Critique', detail: 'five critics, each one lens, fresh context, evidence required, at most 4 objections each' },
    { title: 'Triage', detail: 'one agent sees every objection: merges duplicates, checks each with a quote, orders the true ones by importance; the report shows the top few' },
  ],
}
// v3 (2026-11-19): the formula rejected true objections; a per-objection true/false verdict (v2) confirmed
// 149 of 152 and tripled the report. Here merge, verify and ranking fold into one agent that compares all objections at once.
// Everything before the Triage phase is unchanged.

// args: {
//   plan: string            -- the plan text (or planPath to read it from)
//   planPath?: string        -- file holding the plan (critics read it)
//   objective: string        -- what the user wants achieved, in their terms
//   context?: string         -- facts already measured / decisions already taken (critics must not relitigate them)
//   repo?: string            -- repo root the plan applies to
//   mode?: 'quick'           -- lenses objective + facts, one verifier (a conclusion in chat, not a whole plan)
//   lenses?: string[]        -- explicit lens keys, overrides mode (add 'method' for a measurement claim)
//   objectiveModel?: string  -- model for the objective critic only (e.g. 'fable' for an epic, migration or access-control plan);
//                               critics and triage run on opus (2026-11-18: no need for the session model there)
// }
// args: JSON, or the plain form "[quick] <path> [<path> ...]" (2026-11-30: the plain form crashed on JSON.parse)
const parseArgs = (s) => {
  s = s.trim()
  if (s.startsWith('{')) return JSON.parse(s)
  const w = s.split(/\s+/)
  const mode = w[0] === 'quick' ? w.shift() : undefined
  return { mode, planPath: w.join(' ') }
}
const a = (typeof args === 'string' ? parseArgs(args) : args) || {}
if (!a.plan && !a.planPath) throw new Error('plan-review-gate: pass plan or planPath (got keys: ' + Object.keys(a).join(', ') + ')')
const planRef = a.planPath ? `Read the plan from ${a.planPath}.` : `Plan:\n<<<\n${a.plan || '(missing)'}\n>>>`
const brief = `${planRef}\n\nObjective (the user's words): ${a.objective || "(not given: take it from the plan's own Objective section)"}\n`
  + `Repo: ${a.repo || '(current working directory)'}\n`
  + (a.context ? `Already settled — do not relitigate, build on it:\n${a.context}\n` : '')

// Each lens is one miss that slipped past self-critique (2026-10-14).
const LENSES = [
  {
    key: 'objective',
    prompt: `Does the plan achieve the objective AT ALL? Trace its mechanism end to end against how the system really works: read the code paths, settings, middleware, wiring it relies on. Look for a mechanism that runs and passes but does not produce what the objective needs (e.g. a test setup that never exercises the real component).`,
  },
  {
    key: 'prior-art',
    prompt: `Does what the plan builds already exist? Search the repo (shared helpers, existing scripts, plugins, workflows), the installed dependencies (pyproject / lockfiles / package.json) and standard tools or open source (web search allowed). Name the existing thing and how much of the plan it replaces.`,
  },
  {
    key: 'durability',
    prompt: `What does the plan leave behind that goes stale or needs upkeep: committed snapshots or generated output, hard-coded lists, line-number references in docs, duplicated rules, data that drifts from code. Who would have to maintain it, and what breaks silently when nobody does?`,
  },
  {
    key: 'constraints',
    prompt: `Which constraints or costs does the plan assume without having checked them: infra capacity (CI runners, memory, concurrency), permissions and secrets, runtime cost per PR or per run, rollout and migration risk, effects on other teams or users. Flag every assumption stated as fact without a probe, and say what probe would settle it.`,
  },
  {
    key: 'verification',
    prompt: `How will anyone know the plan worked? Is there a planned check that would FAIL if the plan's own mechanism were broken (mutation or fault injection, a live probe against the real system), not only green tests? Is the riskiest part verified where it actually runs (e.g. CI, prod-like env), or only simulated?`,
  },
  {
    key: 'facts',
    prompt: `List every factual claim the text rests on (how the code behaves, what data exists, counts, what a consumer uses, what is unused, a root cause). Check each yourself against the code, the data or a live read-only probe. Flag each claim that is false, stated as fact while unchecked, or checked on a sample too small to carry it (one endpoint, one stand, one run).`,
  },
  {
    key: 'method',
    prompt: `For each measured claim (faster, slower, regression, N times, no change): is there a baseline on the same data and machine, enough repeats, isolation from run order and caches, data shaped like production? Would the conclusion survive rerunning the operation alone with versions alternating? Flag conclusions the measurement does not carry.`,
  },
]
const QUICK = ['objective', 'facts']
const wanted = a.lenses || (a.mode === 'quick' ? QUICK : ['objective', 'prior-art', 'durability', 'constraints', 'verification'])
const ACTIVE = LENSES.filter(l => wanted.includes(l.key))

const OBJECTIONS = {
  type: 'object',
  properties: {
    objections: {
      type: 'array',
      maxItems: 4,
      items: {
        type: 'object',
        properties: {
          title: { type: 'string' },
          claim: { type: 'string' },      // what is wrong with the plan
          evidence: { type: 'string' },   // file:line, command + output, or URL — required, no evidence = no objection
          severity: { type: 'string', enum: ['blocker', 'major', 'minor'] },
          suggestion: { type: 'string' },
        },
        required: ['title', 'claim', 'evidence', 'severity'],
      },
    },
    checked: { type: 'string' },
  },
  required: ['objections', 'checked'],
}

const CHECKED_NOTE = `\n\nRun shell commands with absolute paths or \`git -C <repo>\`; \`cd\` is refused here. Fill \`checked\` with 2-5 sentences naming the code, files, commands or sources you actually examined. An empty objections list without a substantive \`checked\` counts as NOT reviewed. Return ONLY via the StructuredOutput tool.`
const shallow = (r) => !!r && (r.objections || []).length === 0 && String(r.checked || '').trim().length < 80
const critique = async (lens, retry) => {
  try {
    return await agent(
      `You are an independent critic of a plan not yet implemented, or of a conclusion about to be given to the user (recommendation, verdict, root cause, measurement). Your single lens: ${lens.key}.\n${lens.prompt}\n\n`
      + `Try to prove the plan wrong through this lens only. Every objection needs evidence you gathered yourself from the code and sources as they are now; skip anything you cannot back. At most 4 objections, most severe first. Severity: blocker = the objective is not reached; major = reached at a clearly avoidable cost or risk; minor = worth a line in the plan.\n\n${brief}`
      + (retry ? '\nIMPORTANT: your ONLY deliverable is one StructuredOutput call (objections: [] when you find nothing).' : '')
      + CHECKED_NOTE,
      { label: retry ? `critic:${lens.key}:retry` : `critic:${lens.key}`, phase: 'Critique', schema: OBJECTIONS,
        model: (lens.key === 'objective' && a.objectiveModel) || 'opus', effort: 'medium' },  // measured 2026-12-03: medium kept 9/10 seeded flaws, low 7, high 8
    )
  } catch (e) {
    log(`critic:${lens.key} failed: ${(e && e.message) || e}`)
    return null
  }
}

const unreviewed = []
const critiques = await pipeline(ACTIVE, async (lens) => {
  let r = await critique(lens, false)
  if (!r || shallow(r)) r = await critique(lens, true)
  if (!r || shallow(r)) {
    unreviewed.push(lens.key)
    log(`LENS '${lens.key}' UNREVIEWED — not clean, rerun it`)
    return []
  }
  return (r.objections || []).map(o => ({ ...o, lens: lens.key }))
})

// Barrier on purpose: the same flaw is often found through several lenses (2026-10-14 blind run:
// one blocker four times, 81 verifier agents). Fold duplicates before paying for verification.

phase('Triage')
const raw = critiques.flat().filter(Boolean)
const TOP = 5
const TRIAGE = {
  type: 'object',
  properties: {
    findings: {
      type: 'array',
      items: {
        type: 'object',
        properties: {
          ids: { type: 'array', items: { type: 'integer' } },
          title: { type: 'string' },
          holds: { type: 'boolean' },
          quote: { type: 'string' },
          reason: { type: 'string' },
          importance: { type: 'string', enum: ['defeats', 'weakens', 'minor'] },
          accepted_risk: { type: 'boolean' },
          fix: { type: 'string' },   // one line: what to change in the plan
        },
        required: ['ids', 'title', 'holds', 'quote', 'reason', 'importance', 'accepted_risk', 'fix'],
      },
    },
  },
  required: ['findings'],
}
const TRIAGE_PROMPT = `Independent critics raised the objections below against a plan. In one pass, checking the plan and the code yourself (read the plan, open each file:line, rerun commands). Run shell commands with absolute paths or \`git -C <repo>\`; \`cd\` is refused here.\n`
  + `1. Merge objections that state the SAME underlying flaw (same cause, even if worded or evidenced differently) into one finding and list their ids. Every id appears in exactly one finding.\n`
  + `2. For each finding decide holds: true only if you confirmed the claim yourself, as stated, for this plan and this code. quote: the exact text that decides it, copied verbatim: a plan line, or file:line with that line's text, or a command with its output. With no quote, holds must be false.\n`
  + `3. Compare the findings that hold against each other and order them from the one that most threatens the objective to the least. importance: defeats = the objective is not reached; weakens = reached at a clearly avoidable cost or risk; minor = a preference or worth a line in the plan. accepted_risk: true only if the plan itself names this exact risk and accepts it with a reason that still holds. fix: one line, the change to the plan that removes it.\n`
  + `Return the findings that hold first, most important first, then the findings that do not hold.\n`
const listing = (xs) => xs.map((o, i) => `${i}. [${o.lens}/${o.severity}] ${o.title} — ${o.claim}\n   evidence: ${o.evidence}`).join('\n')
let t = null
if (raw.length) {
  try {
    t = await agent(`${TRIAGE_PROMPT}\nObjections:\n${listing(raw)}\n\n${brief}`, { label: 'triage', phase: 'Triage', schema: TRIAGE, model: 'opus', effort: 'medium' })
  } catch (e) { log(`triage failed: ${(e && e.message) || e}`) }
}
const findings = ((t && t.findings) || []).map(f => ({ ...f, ids: (f.ids || []).filter(i => Number.isInteger(i) && raw[i]) }))
const seen = new Set(findings.flatMap(f => f.ids))
const lost = raw.map((_, i) => i).filter(i => !seen.has(i))
const holding = findings.filter(f => f.holds && String(f.quote || '').trim())
const top = holding.filter(f => !f.accepted_risk).slice(0, TOP)
const more = holding.filter(f => !f.accepted_risk).slice(TOP)
const accepted = holding.filter(f => f.accepted_risk)
const failed = raw.length > 0 && !t
log(`plan gate v3: top ${top.length} of ${holding.length} true finding(s) from ${raw.length} objection(s), ${accepted.length} accepted in the plan`
  + (top.some(f => f.importance === 'defeats') ? ' — the objective is not reached, revise the plan before code or tickets' : '')
  + (lost.length ? ` — ${lost.length} objection(s) not triaged: ${lost.join(', ')}` : '')
  + (failed ? ' — TRIAGE FAILED, rerun' : '')
  + (unreviewed.length ? ` — UNREVIEWED lenses: ${unreviewed.join(', ')}` : ''))
const brief_ = (f) => ({ title: f.title, importance: f.importance, quote: f.quote, reason: f.reason, fix: f.fix,
  lenses: [...new Set(f.ids.map(i => raw[i].lens))] })
return {
  verdict: (unreviewed.length || failed) ? 'incomplete' : top.some(f => f.importance === 'defeats') ? 'revise' : 'proceed',
  objections: top.map(brief_),
  more: more.map(brief_),
  accepted_risks: accepted.map(f => ({ title: f.title, reason: f.reason })),
  rejected: findings.filter(f => !holding.includes(f)).map(f => ({ title: f.title, reason: f.reason, ids: f.ids })),
  raw_count: raw.length,   // the objections themselves stay in journal.jsonl
  lost,
  unreviewed,
}
