#!/bin/sh
# Before one-shot agents write outside a repository: their file lists are disjoint, and a snapshot exists.
set -eu
[ $# = 1 ] && [ -f "$(ls "$1"/list-*.txt 2>/dev/null | head -n 1)" ] ||
  { echo "usage: oneshot-before.sh <scratch dir holding list-*.txt, one absolute path per line>" >&2; exit 2; }
S=$1
[ ! -e "$S/before.tar" ] || { echo "$S/before.tar exists (the undo copy): use a new scratch dir" >&2; exit 1; }
grep -h '' "$S"/list-*.txt > "$S/all.txt"   # unlike cat, ends every file with a newline
while IFS= read -r f; do
  case $f in
    /*) if [ -f "$f" ] && [ ! -L "$f" ]; then
          # One spelling per file: resolves //, /./, .. and symlinked directories.
          d=$(cd "${f%/*}/" && pwd -P); printf '%s\n' "$d/${f##*/}"; continue
        fi ;;
  esac
  echo "not a regular file at an absolute path: $f" >&2; exit 1
done < "$S/all.txt" > "$S/real.txt"
mv "$S/real.txt" "$S/all.txt"
dup=$(sort "$S/all.txt" | uniq -d)
[ -z "$dup" ] || { printf '%s\n' "$dup" | sed 's/^/OVERLAP: /'; exit 1; }
tar -cPf "$S/before.tar" -T "$S/all.txt"
echo "snapshot: $(grep -c '' "$S/all.txt") files"
