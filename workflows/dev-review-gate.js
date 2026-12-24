export const meta = {
  name: 'dev-review-gate',
  description: 'Review a finished change: refuses to start without green tests, a live-smoke result and a risk list, then parallel reviewers, each finding scored by independent verifiers',
  whenToUse: 'a change is implemented and committed, its tests are green and the live smoke ran (or is pending); before it is merged',
  phases: [
    { title: 'Gate', detail: 'refuse to proceed without green tests + a live-smoke result' },
    { title: 'Review', detail: 'parallel reviewers over the changed files' },
    { title: 'Verify', detail: 'adversarially verify each finding (refute by default)' },
  ],
}

// Usage (the lead, after an executor's package):
//   Workflow({name: 'dev-review-gate', args: {files, specPath, changeType, testsGreen: true, branch, head,
//     smoke: {tier, result: 'pass'}, risks: '<path to risks.md>', isBackend: true, hasDataAccess: true}})
// Read the result in this order: blockers -> unreviewed (re-run, never "clean") -> findings (confirmed: fix)
// -> contested (below the bar but a verifier rated it real: the lead triages EACH one, fix or refute with a
// reason; 2026-12-03: 2 real defects sat here, mu 68 / sd 20 and mu 56 / sd 27) -> all_findings.
// args: {
//   files: string[], specPath?: string, changeType?: string,
//   testsGreen: boolean,
//   branch: string,  // the branch under review; checked out in `tree`, or else in the SESSION cwd
//   tree?: string,   // absolute path of the worktree holding `branch` (e.g. an executor's); reviewers read files
//                    // there, so the session never switches its own checkout (2026-12-09: lead in the main checkout)
//   head?: string,   // optional commit sha (prefix ok) that must be HEAD
//   smoke: { tier: string, result: 'pass'|'fail'|'pending', userSkip?: boolean } | null,
//     'pending' = the smoke has not run yet: reviewers run, the verdict stays 'incomplete' until a
//     re-run with the real result (2026-11-25: a 'pass' sent before the smoke ran looked final)
//   risks: string,   // path to the risk list file, or 'none: <reason>'
//   isBackend?: boolean, hasDataAccess?: boolean
// }
// args may arrive as a JSON-encoded string depending on the caller's harness
const a = (typeof args === 'string' ? JSON.parse(args) : args) || {}
const files = a.files || []
const fileList = files.join('\n') || '(no file list provided — discover from git status)'

// --- Gate: the live-smoke + tests check, as code that cannot be rationalized past ---
phase('Gate')
const blockers = []
if (!a.testsGreen) blockers.push('tests not green — fix before review')
if (!a.smoke || !a.smoke.result) {
  blockers.push('LIVE SMOKE MISSING — it is mandatory; run it (or pass an explicit user-granted skip via smoke.userSkip)')
} else if (a.smoke.result === 'pending') {
  log('live smoke PENDING — reviewers run, but the verdict is "incomplete" until the gate is re-run with the result')
} else if (!String(a.smoke.result).startsWith('pass') && !a.smoke.userSkip) {
  blockers.push(`live smoke result="${a.smoke.result}" — must pass (or carry an explicit user skip)`)
}
const rawRisks = typeof a.risks === 'string' ? a.risks.trim() : ''
let risksPath = null
if (!rawRisks || (rawRisks.startsWith('none:') && !rawRisks.slice(5).trim())) {
  blockers.push("RISK LIST MISSING — run the risk agent first (delegate skill) or pass risks: 'none: <reason>'")
} else if (!rawRisks.startsWith('none:')) {
  const RISKS_CHECK = {
    type: 'object',
    properties: { exists: { type: 'boolean' } },
    required: ['exists'],
  }
  const rc = await agent(
    `Run: test -f ${JSON.stringify(rawRisks)} && echo yes || echo no\nReturn exists: true if yes, false if no via StructuredOutput. Do nothing else. Run shell commands with absolute paths or \`git -C <repo>\`; \`cd\` is refused here.`,
    { label: 'gate:risks', phase: 'Gate', schema: RISKS_CHECK, model: 'sonnet' },
  ).catch(() => null)
  if (!rc || !rc.exists) {
    blockers.push(`risk list path does not exist: ${rawRisks}`)
  } else {
    risksPath = rawRisks
  }
}
log(blockers.length ? `GATE BLOCKED — ${blockers.join('; ')}` : `gate ok — tests green, smoke present (${a.smoke.tier || 'n/a'})`)
if (blockers.length) return { gate: 'fail', blockers, findings: [] }

// Reviewers work in the session cwd, whatever worktree the change lives in (2026-11-06:
// a fix in an agent worktree got a clean verdict for another branch). Ask one agent
// what that cwd has checked out and refuse on a mismatch.
if (!a.branch) {
  const msg = 'args.branch missing — name the branch under review; reviewers read the session cwd'
  log(`GATE BLOCKED — ${msg}`)
  return { gate: 'fail', blockers: [msg], findings: [] }
}
const WHERE = {
  type: 'object',
  properties: { toplevel: { type: 'string' }, branch: { type: 'string' }, head: { type: 'string' } },
  required: ['toplevel', 'branch', 'head'],
}
const tree = typeof a.tree === 'string' && a.tree.startsWith('/') ? a.tree.replace(/\/+$/, '') : null
if (a.tree && !tree) {
  const msg = `args.tree must be an absolute path, got ${JSON.stringify(a.tree)}`
  log(`GATE BLOCKED — ${msg}`)
  return { gate: 'fail', blockers: [msg], findings: [] }
}
const git = tree ? `git -C ${JSON.stringify(tree)}` : 'git'
const where = await agent(
  `Run exactly: ${git} rev-parse --show-toplevel HEAD && ${git} branch --show-current (${tree ? 'no cd' : 'in your current directory, no cd'}). `
  + 'Lines 1-3 are toplevel, head (full sha), branch (empty when detached). Return them via StructuredOutput. Do nothing else.',
  { label: 'gate:where', phase: 'Gate', schema: WHERE, model: 'sonnet' },
).catch(() => null)
const whereBlock = !where
  ? `could not read ${tree || 'the session checkout'} (git rev-parse failed)`
  : where.branch !== a.branch
    ? `${where.toplevel} is on '${where.branch}', not '${a.branch}' — ${tree ? 'pass the tree that holds it' : 'check the branch out in the session worktree first, or pass tree'}`
    : a.head && !where.head.startsWith(a.head)
      ? `${where.toplevel} HEAD ${where.head.slice(0, 12)} is not ${a.head} — commit or pull first`
      : null
if (whereBlock) {
  log(`GATE BLOCKED — ${whereBlock}`)
  return { gate: 'fail', blockers: [whereBlock], findings: [] }
}
log(`reviewing ${where.branch} @ ${where.head.slice(0, 12)} in ${where.toplevel}`)
const treeNote = tree ? ` The code under review lives in ${where.toplevel}, not in your working directory: read every file by its absolute path there and run git as \`git -C ${where.toplevel}\`.` : ''
const target = `\nReview target: branch ${where.branch} @ ${where.head.slice(0, 12)} in ${where.toplevel}; name that commit in \`checked\`.${treeNote}`

// --- Review: one reviewer per applicable dimension, in parallel, structured output ---
const FINDINGS = {
  type: 'object',
  properties: {
    findings: {
      type: 'array',
      items: {
        type: 'object',
        properties: {
          title: { type: 'string' },
          file: { type: 'string' },
          line: { type: 'integer' },
          severity: { type: 'string' },
          confidence: { type: 'integer' },
          suggestion: { type: 'string' },
        },
        required: ['title', 'file', 'severity', 'confidence'],
      },
    },
    // what was actually verified — an empty findings list without it is not "clean"
    checked: { type: 'string' },
  },
  required: ['findings', 'checked'],
}
const VERDICT = {
  type: 'object',
  properties: {
    realness: { type: 'integer' }, // 0-100: how real/severe this finding is
    isReal: { type: 'boolean' },
    reason: { type: 'string' },
  },
  required: ['realness', 'isReal'],
}

// μ − Z·σ uncertainty-discounted confirmation (inspired by TrueSkill's μ−3σ; here
// σ = disagreement across N independent verifiers given DIFFERENT lenses). A finding
// is confirmed only when verifiers BOTH rate it real (high μ) AND agree (low σ) — so
// a severe-but-contested finding is dropped. Z/CONFIRM_THRESHOLD empirically
// validated (2026-07-01): on a labelled real/noise
// finding set, Z=1.0/60 → F1=1.0 (precision 1.0, recall 1.0), and the σ-penalty
// correctly dropped a contested false-positive one verifier had rated 65. Re-tune
// with more/borderline findings.
const VERIFIERS_PER_FINDING = 3
const Z = 1.0
const CONFIRM_THRESHOLD = 60
const LENSES = [
  'correctness — does the code actually do what the finding claims?',
  'impact — would this really cause a bug/leak/regression in practice, not just in theory?',
  'reproducibility — can you point to the exact line/path that fails?',
]
const gateFinding = (scores) => {
  const n = scores.length || 1
  const mu = scores.reduce((s, x) => s + x, 0) / n
  const sd = Math.sqrt(scores.reduce((s, x) => s + (x - mu) ** 2, 0) / n)
  return { mu: Math.round(mu), sd: Math.round(sd), lower: Math.round(mu - Z * sd), confirmed: mu - Z * sd >= CONFIRM_THRESHOLD }
}

const dims = [{
  key: 'code',
  agentType: 'code-reviewer',
  prompt: `Review the changed code for bugs, logic errors, edge cases, silent failures, and spec/plan alignment. Confidence >= 80 only. Backend scope. Read the diff/files yourself. Return the result ONLY via the StructuredOutput tool (findings: [] when clean); call it before writing prose.\nFiles:\n${fileList}\nSpec: ${a.specPath || '(none)'}`,
}]
if (a.isBackend !== false) dims.push({
  key: 'security',
  agentType: 'security-reviewer',
  prompt: `Security review: auth bypass, cross-tenant/data leaks, injection, multi-tenant isolation. Confidence >= 80 only. Read the files. Return the result ONLY via the StructuredOutput tool (findings: [] when clean); call it before writing prose.\nFiles:\n${fileList}`,
})
if (a.hasDataAccess !== false) dims.push({
  key: 'perf',
  agentType: 'performance-reviewer',
  prompt: `Performance review: N+1, unbounded querysets, missing indexes, filter-after-fetch, cartesian products. Only real high-confidence issues — don't manufacture. Read the files. Return the result ONLY via the StructuredOutput tool (findings: [] when clean); call it before writing prose.\nFiles:\n${fileList}`,
})

// Reviewer agents (custom agentTypes) have repeatedly finished WITHOUT calling
// StructuredOutput (3 incidents 09/2026: code x2, security x1) — the dimension
// then silently vanished from the result and empty findings read as "clean".
// Ladder: attempt 1 = custom agentType; attempt 2 = default workflow subagent
// (native schema handling); still nothing -> the dimension is reported in
// `unreviewed` and MUST be re-run by the caller, never treated as clean.
// An agentType this machine lacks fails attempt 1 the same way (reviewOnce returns null), so attempt 2 reviews that dimension.
// A reviewer that returns findings: [] after a few tool calls has not reviewed
// anything (5 incidents 09/2026; on 2026-09-23 three dims came back empty in 33 s
// and a manual opus review then found a real bug). `checked` must say what was
// verified; an empty result without a substantive `checked` counts as shallow.
const CHECKED_NOTE = `\n\nRun shell commands with absolute paths or \`git -C <repo>\`; \`cd\` is refused here. Also fill \`checked\`: 2-5 sentences naming the files, code paths and failure scenarios you actually traced. An empty findings list without a substantive \`checked\` is treated as NOT reviewed.`
const riskNote = risksPath
  ? `\nRead the lead's list of risks to check first from ${risksPath}: verify each item in the code and give its verdict (bug / not a bug / cannot tell) with file:line; the list is not exhaustive.`
  : ''
const shallow = (r) => !!r && (r.findings || []).length === 0 && String(r.checked || '').trim().length < 80
const reviewOnce = async (d, retry) => {
  const opts = { label: retry ? `review:${d.key}:retry` : `review:${d.key}`, phase: 'Review', schema: FINDINGS, effort: 'high' }
  if (!retry) opts.agentType = d.agentType
  else opts.model = 'opus' // the retry has no agent definition to pin the model
  const prompt = (retry
    ? `${d.prompt}\n\nIMPORTANT: your ONLY deliverable is a single StructuredOutput call matching the schema (findings: [] when clean). Ending without that call fails the task.`
    : d.prompt) + target + riskNote + CHECKED_NOTE
  try {
    return await agent(prompt, opts)
  } catch (e) {
    log(`review:${d.key}${retry ? ' (retry)' : ''} failed: ${(e && e.message) || e}`)
    return null
  }
}

const unreviewed = []
const reviewed = await pipeline(
  dims,
  async (d) => {
    let res = await reviewOnce(d, false)
    if (!res || shallow(res)) {
      if (res) log(`review:${d.key} came back empty without a substantive 'checked' — retrying`)
      res = await reviewOnce(d, true)
    }
    if (!res || shallow(res)) {
      unreviewed.push(d.key)
      log(`DIMENSION '${d.key}' UNREVIEWED after retry (${res ? 'shallow empty result' : 'no result'}) — NOT clean, re-run it standalone`)
    }
    return res
  },
  // Each finding gets N independent verifiers, each on a DIFFERENT lens, scoring
  // 0-100 realness. The spread across them is the uncertainty σ.
  (res, d) => parallel((res?.findings || []).map(f => () =>
    parallel(Array.from({ length: VERIFIERS_PER_FINDING }, (_, k) => () =>
      agent(
        `Score 0-100 how REAL this ${d.key} finding is, via the lens: ${LENSES[k % LENSES.length]}\n`
        + `Be skeptical — 0 = spurious/false-positive, 100 = definitely real. Return realness (0-100) + isReal. Run shell commands with absolute paths or \`git -C <repo>\`; \`cd\` is refused here.\n`
        + `Finding: ${JSON.stringify(f)}\nFiles:\n${fileList}${treeNote}`,
        { label: `verify:${f.file || d.key}:${k}`, phase: 'Verify', schema: VERDICT, model: 'opus', effort: 'high' },
      ).then(v => (v && typeof v.realness === 'number' ? v.realness : 0))
    )).then((scores) => ({ ...f, dimension: d.key, realness: scores, gate: gateFinding(scores) }))
  )),
)

const all = reviewed.flat().filter(Boolean)
const confirmed = all.filter(f => f.gate.confirmed)
// Below the bar but not dismissed: the mean says "probably real" or one verifier is sure. The bar was
// calibrated to drop a contested FP rated 65 by one verifier, so this list is for the lead's triage, not
// auto-confirmed (2026-12-03: two real defects dropped as unconfirmed).
const CONTESTED_MU = 50
const CONTESTED_ANY = 80
const contested = all.filter(f => !f.gate.confirmed && (f.gate.mu >= CONTESTED_MU || f.realness.some(s => s >= CONTESTED_ANY)))
log(`μ−${Z}σ gate: ${confirmed.length}/${all.length} finding(s) confirmed `
  + `(threshold ${CONFIRM_THRESHOLD}, ${VERIFIERS_PER_FINDING} verifiers/finding)`
  + (contested.length ? ` — ${contested.length} CONTESTED (triage each: fix or refute with a reason)` : '')
  + (unreviewed.length ? ` — UNREVIEWED dimensions: ${unreviewed.join(', ')}` : ''))
const smokePending = a.smoke.result === 'pending'
return {
  gate: smokePending ? 'incomplete' : unreviewed.length ? 'pass-with-unreviewed' : 'pass',
  reviewed_commit: where.head,
  blockers: smokePending ? ['live smoke pending: run it, then re-run the gate with smoke.result (reviews come from cache)'] : [],
  findings: confirmed, contested, all_findings: all, unreviewed,
}
