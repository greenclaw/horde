# Contributing

Issues are welcome: bugs, ideas and questions.

A good bug report holds:

- the horde version (`horde version`),
- the command you ran,
- its output.

Pull requests from outside are not accepted for now and will be closed with a pointer to an issue. The project is early and its formats change without notice.

To report a vulnerability, see [SECURITY.md](SECURITY.md).

Horde is licensed under AGPL-3.0 (see [LICENSE](LICENSE)).

## Building from source

```bash
git clone https://github.com/greenclaw/horde.git
cd horde
make install        # runs go test, builds bin/horde, copies it to ~/.local/bin/horde
horde install       # copies the delegate skill and the review workflows from the binary, writes the hooks
```

The installed skill and workflows are copies, in a clone too: to run your edit of `skills/delegate` or `workflows/`, run `make install && horde install`.
