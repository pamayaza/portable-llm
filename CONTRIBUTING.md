# Contributing to portable-llm

Thank you for thinking about helping. This project is small and early, so every bug report and every fix matters.

By taking part you agree to follow the [Code of Conduct](CODE_OF_CONDUCT.md). Your contributions are licensed under the [PolyForm Noncommercial License 1.0.0](LICENSE), like the rest of the project, and by sending one you also agree that the owner may license it under other terms, including commercial licenses. Pull requests are limited to collaborators for now.

## Ways to help

- **Report a bug.** Open an issue with the bug report form. Say what you did, what you expected and what happened. Paste the command you ran and its output, but never a real access token.
- **Test on a system we cannot test.** Linux, macOS, a real USB stick, a real GPU and real models are the biggest gaps (see "Status and limitations" in the [README](README.md)). A report that says "it worked" or "it failed like this" is very valuable.
- **Improve the documentation.** If something confused you, it will confuse others. Fix it or open an issue.
- **Suggest a fix or a feature.** Open an issue that says what you would change and why. Pull requests are limited to collaborators for now, so the maintainer applies the change and credits you in the changelog if you wish.
- **Security problems** do not go in public issues: read [SECURITY.md](SECURITY.md).

## Set up

You need [Go](https://go.dev/dl/) (the version in `go.mod` or newer) and Git. The project uses only the Go standard library, so there is nothing else to install.

```
git clone <the repository address>
cd portable-llm
go build ./...
go test ./...
```

On Windows you can also build every target and the checksum file with `powershell -NoProfile -File scripts\build.ps1`.

## Where things are

[docs/architecture.md](docs/architecture.md) explains how the code is organised. The folder layout, in short:

- `src/cmd/` holds the three programs: `llm-pack`, `llm-run` and `llm-wizard`.
- `src/internal/` holds one package per job (`manifest`, `pack`, `hf`, `runtime`, `vcruntime`, `hw`, `launch`, `selector`, `browser`, `drives`, `diskformat`, `releases`, `webfont`, `sysarch`, `wizard`).
- Unit tests sit next to the code (`*_test.go`). End-to-end and documentation tests are in `tests/` (`tests/e2e`, `tests/wizard`, `tests/docs`).
- `scripts/` holds the build and check scripts.

## Rules for changes

1. **Everything is in English**: code comments, error messages, documentation, the selector page. A test fails if a Spanish accented letter slips in.
2. **Standard library only.** Do not add dependencies without discussing it in an issue first.
3. **Tests never use the real network, a real model or a real llama.cpp program.** Use `net/http/httptest` on loopback and the fake server technique already used in the `launch` tests and in `tests/e2e` and `tests/wizard`.
4. **Format and check your code**: run `go fmt ./...` and `go vet ./...`.
5. **Add or update tests** for every change in behaviour. A bug fix comes with a test that fails without the fix.
6. **Keep the documentation true.** If you change a flag, a message or a file name, update the [README](README.md) and [docs/](docs/) in the same pull request. `go test ./tests/docs/...` checks the key sections, the links and the language.
7. **Never commit** models (`*.gguf`), llama.cpp programs, `.exe` or `.dll` files, tokens, or personal paths. Run the readiness check before you push:

   ```
   powershell -NoProfile -File scripts\check-public-ready.ps1
   ```

   It fails if it finds a user-profile path, an e-mail address, a key or token, or a forbidden file type.
8. **Security-sensitive code** (zip extraction, paths, tokens, the selector and wizard pages) deserves extra care: add a test for the attack you are guarding against.

## Commits and pull requests

These rules are for collaborators, the only people who can open pull requests for now.

- Write short commit messages in the form `type: what changed`, for example `fix: refuse a zip entry that climbs out of the pack` or `docs: explain exFAT`. Common types are `feat`, `fix`, `docs`, `test`, `build` and `chore`.
- Keep a pull request focused on one thing.
- Fill in the pull request template, and say how you tested the change and on which system.
- Continuous integration runs the same `go vet`, `go test` and readiness checks. Please make sure they pass.

## Questions

If something is unclear, open an issue and ask. A question that shows the documentation is missing something is a contribution too.
