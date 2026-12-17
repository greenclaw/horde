#!/bin/sh
# After the agents: every line they removed is still a whole line of one of the kept files.
# A reworded line counts as lost (false positive); a removed line equal to another kept line passes.
set -eu
[ $# -ge 1 ] && [ -f "$1/before.tar" ] ||
  { echo "usage: oneshot-after.sh <scratch dir of oneshot-before.sh> [file that must keep removed lines]..." >&2; exit 2; }
S=$1; shift
rm -rf "$S/before"; mkdir "$S/before"; tar -xf "$S/before.tar" -C "$S/before"
: > "$S/removed.txt"
: > "$S/added.txt"
while IFS= read -r f; do
  now=$f; [ -f "$f" ] || now=/dev/null   # a deleted file removed every line
  diff -a "$S/before$f" "$now" > "$S/d.txt" || [ $? = 1 ]
  sed -n '/^< [[:space:]]*$/d; s/^< //p' "$S/d.txt" >> "$S/removed.txt"   # blank lines carry nothing
  sed -n 's/^> //p' "$S/d.txt" >> "$S/added.txt"
done < "$S/all.txt"
echo "unverified markers added: $(grep -ci 'unverified' "$S/added.txt" || true), without a check: $(grep -i 'unverified' "$S/added.txt" | grep -vc 'check:' || true)"
grep -h '' /dev/null "$@" > "$S/kept.txt" || [ $? = 1 ]
grep -a -vxFf "$S/kept.txt" "$S/removed.txt" > "$S/lost.txt" || [ $? = 1 ]
echo "removed: $(grep -c '' "$S/removed.txt" || true) lost: $(grep -c '' "$S/lost.txt" || true)"
[ ! -s "$S/lost.txt" ] || { sed 's/^/LOST: /' "$S/lost.txt"; exit 1; }
