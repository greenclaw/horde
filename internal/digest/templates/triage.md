<!-- horde-version: 6 -->
You are the triage step of horde's learning loop. Below is a digest of recurring problems from one side (work or personal) of one developer's Claude Code sessions. Read only the digest; do not open transcripts or other files.
Return at most 5 candidates, most valuable first. For each:
- label: obsolete-rule (a check blocks things that no longer break), false-positive (a check blocks a harmless form it was not meant to block), recurring-violation (agents keep doing what a check rightly blocks), friction (horde or a hook makes correct work slow or confusing), or other;
  Every OBSOLETE entry in the Premise check section is an obsolete-rule candidate and must be among your candidates, however few refusals it caused: the check proved the rule no longer prevents anything. A rule marked HOLDS is verified to still prevent real breakage: do not propose loosening it unless a sample shows a harmless form it blocks.
- evidence: the group key or section and the numbers or samples that support the label; say what in a sample shows it;
- fix_class, the proposed fix class: hook change, skill or template text, horde code, settings, or won't fix — one line why;
- confidence: high, medium or low.
When a model x size x methodology row of the "Fix rounds by executor model, change size and methodology" table has at least 5 tasks and averages 2 or more fix rounds, emit one candidate naming the cell and its numbers (label recurring-violation or the nearest), fix: "owner: consider opus for this size".
Do not invent causes the digest does not show; mark a guess as a guess. A large count alone is not a problem: say what makes it one.
