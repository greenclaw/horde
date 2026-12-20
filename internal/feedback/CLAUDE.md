# internal/feedback

`internal/feedback/` (package feedback, `feedback.go`) is the feedback store, shared by `horde feedback` (`internal/watch/feedback.go`) and the stop hook's own refusals (`internal/hooks/`).

- One append-only `<data dir>/feedback.jsonl` for the machine (`repo.DataDir`: `$HORDE_HOME`, else `$XDG_DATA_HOME/horde`, else `~/.local/share/horde`).
- A row keeps the first 4000 bytes of its text (`MaxText`); long texts keep their full copy in `<data dir>/feedback/<id>.txt` (written first, never over another text; the row gets `cut`: the full length); a failed copy still appends the row (`FullTextError`, `horde feedback` exits 1 with the id); a failed row removes the copy it wrote.
