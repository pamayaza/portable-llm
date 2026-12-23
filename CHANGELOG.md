# Changelog

All notable changes to this project are recorded here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project aims to follow [Semantic Versioning](https://semver.org/spec/v2.0.0.html) once it has a first release.

## [Unreleased]

## [0.1.0] - 2026-12-22

First release. It is an early version: it was tried mostly on Windows, with a few checks on Linux in virtual machines. Read "Status and limitations" in the README, and the "Tested" and "Known limitations" sections below, before you rely on it.

### Added

- The license is the PolyForm Noncommercial License 1.0.0: free for personal use, study, research, hobby projects and noncommercial organizations; companies and any commercial use need a commercial license (`docs/commercial-license.md`). The source is available; this is not an open-source license.
- The full text of the licenses of the third-party software is in `docs/third-party-licenses.txt`, and every release archive carries it as `THIRD-PARTY-LICENSES.txt`: the Go runtime and standard library built into the programs (BSD 3-Clause), the Manrope font (SIL OFL 1.1), llama.cpp (MIT), and a note on the Microsoft, NVIDIA and model licenses, which are not reproduced. `NOTICE.md` lists them.
- One Windows pack can hold both Intel or AMD (x64) and ARM runtimes. The x64 runtimes stay in `bin/windows/<backend>` (old packs are unchanged and `format_version` stays 1); the ARM ones go in `bin/windows-arm64/<backend>`. The wizard accepts both choices at once and copies one `llm-run.exe` (x64), which asks Windows for the real processor (`IsWow64Process2`) and starts the matching runtime; an x64-only pack on an ARM PC still runs the x64 runtime under emulation. `llm-run --arch amd64|arm64` chooses by hand, and `llm-run` says which runtime it uses and why, and never switches to another one by itself if a runtime fails to start. The choices are now named "Windows, Intel or AMD PC (CPU)" and "Windows on ARM, ARM PC, such as Snapdragon (CPU)". The ARM runtime, the emulation of the x64 one and the detection of the ARM processor have not been tested on a real ARM PC.
- The same for Linux: x64 runtimes in `bin/linux/<backend>`, ARM ones in `bin/linux-arm64/<backend>`. Linux does not run x64 programs on an ARM PC, so a pack with both gets `llm-run-linux-amd64` and `llm-run-linux-arm64` plus a small `llm-run` script that picks one with `uname -m` (start it with `sh llm-run`; if the program has no execute permission, as on exFAT, the script runs a copy from a temporary folder). Adding the second processor to an existing Linux pack keeps its llm-run program under its new name. `llm-run --arch` refuses an x64 runtime on a Linux ARM PC. Nothing was run on a real ARM PC; the script was tried only with a simulated `uname`.
- The same for macOS: Intel and Apple-chip runtimes in `bin/macos/<backend>` and `bin/macos-arm64/<backend>`, programs `llm-run-macos-amd64` and `llm-run-macos-arm64`, and `llm-run-macos` as a script that picks one (an Apple chip is recognised with `sysctl hw.optional.arm64`, so Rosetta is not needed). Untested on a real Mac.
- New look for the wizard and the launcher: dark by default (light when the system asks for it), one soft blue accent and the Manrope typeface. The font is embedded in the programs (`internal/webfont`, SIL OFL 1.1) and served from the page's own address, so nothing is loaded from the internet; the Content-Security-Policy gains `font-src 'self'`.
- Format a drive from the wizard (Windows only). Step 1 has a "Format a drive..." button for removable drives: exFAT (recommended) or NTFS, a drive name, and the drive letter typed to confirm. It never offers the system drive or a fixed disk, refuses a drive that holds the wizard or a running build or that is no longer the drive you were shown, and needs administrator permission, which Windows asks for itself. Linux and macOS show no button yet.
- Release archives for Windows (`.zip`), Linux (`.tar.gz`) and a third one, `other-systems`, with the programs for Windows on ARM, Linux on ARM and macOS (built, not tested on real hardware), made by `scripts/package-release.sh` from the output of `scripts/build.ps1`. Both extract into one `portable-llm-<version>` folder with a subfolder per system, the layout the wizard already searches for the launchers of other systems. The README now opens with "Download and run"; building from source with Go is still there as the Quick start.
- Chats on the stick, only when asked: `llm-run` asks for the fixed port 18420 when it is free. With `--stick-browser` it opens the chat in Chrome, Brave or Chromium (never Edge) with a profile in `data/browser`, so the conversation list travels with the pack. By default it opens your normal browser and writes no browser profile to the stick. Edge is excluded because it signs a new profile in with the Windows account of the PC and turns sync on, which copied the person's data onto the stick during a test; no command-line option turns that off. A profile that already shows an account or sync is not used. The profile has not been checked on every browser or stick format.
- `skills/` and `mods/` folders (each with a README) in new packs; old packs without them still verify. `llm-run --skills` turns on only llama-server's three read-only tools (`read_file`, `file_glob_search`, `grep_search`); nothing else is enabled and `mods/` is never run.
- The selector page has a "Files" box, off by default, with a visible warning: ticking it starts the model with the same three read-only tools, so the double-click path can let a model read files too (before, only `--skills` could). The tools still read any file the user can read; llama-server cannot confine them to a folder.
- While the file tools are on (the Files box or `--skills`), `llm-run` also passes `--webui-config` with a short system message of behavior rules, so the chat window starts every new chat with it: after "The tool execution was denied" the model must not retry, guess why or try another tool, and must ask what the person wants. Programs that call the API directly do not get it.
- The selector page has a "CPU threads" field under Advanced (the same as `--threads`), because a 24-thread virtual machine ran the model at 0.5 tokens/s with the automatic choice and at normal speed with 8 threads.
- Clearer errors: `llm-run` names the missing system library when the model server cannot load, and `add-runtime` suggests `--os` when a `.tar.gz` is added for Windows.
- `llm-run --threads` and `--gpu-layers` (direct mode).
- `add-hf` refuses a model too big for a FAT32 drive before downloading it.
- Cancelling now stops model copies and runtime extraction at any moment; the wizard removes old leftovers of a killed run and counts the kept archives in its space estimate.

- `llm-pack`: build a pack folder with `init`, `add-model` (a local `.gguf`), `add-hf` (a resumable, hash-checked Hugging Face download), `add-runtime` (the official llama.cpp programs, from a `.zip` or `.tar.gz` file or a URL), `list` and `verify`.
- `llm-run`: launch a pack from where it lives. A local selector page lets you choose the model, the backend (CPU, CUDA or Vulkan) and the port; direct mode skips the page.
- The `pack.json` format, with strict validation of paths, sizes and hashes.
- Protections when adding a runtime: zip-slip checks, limits against zip bombs, and refusal to continue without the llama.cpp license. The same checks apply to `.tar.gz` files, which also refuse hard links and devices.
- Everything the model server writes (temporary files, caches, logs) is kept inside the pack's `data/` folder.
- Hardware detection (NVIDIA GPUs, Vulkan, memory) and an automatic backend recommendation with CPU fallback.
- A FAT32 guard that refuses files of 4 GB or more on a FAT32 stick.
- `scripts/build.ps1`, which builds every target and writes `SHA256SUMS`, and `scripts/check-public-ready.ps1`, which blocks personal data, secrets and forbidden file types.
- `llm-pack add-runtime` reads `.tar.gz` files (the format of the official Linux and macOS llama.cpp releases) as well as `.zip` files. The format is detected from the content of the file, whatever its name. Symbolic links inside a `.tar.gz` are written as plain copies, because exFAT cannot store links.
- `llm-pack add-runtime --archive` and `--extra-archive`, with `--zip` and `--extra-zip` kept as other names for them.
- `llm-pack add-runtime --url` downloads the LICENSE of the same release automatically when the archive has none and the address is an official llama.cpp release on github.com. For any other archive, `--license` is still needed.
- `llm-pack add-vcruntime`: copies the Microsoft Visual C++ runtime DLLs (`vcruntime140.dll`, `vcruntime140_1.dll`, `msvcp140.dll`) from the PC that builds the pack (its Windows `System32` folder, or `--from <folder>`) next to `llama-server.exe`, and writes `licenses/vcruntime-NOTICE.txt`. The files stay under Microsoft's own terms.
- `llm-run --ctx <n>`: sets the context size. The default is 8192 tokens with a single slot.
- On Windows, `llm-run` binds the model server to itself with a job object, so the server ends when the launcher ends, even if the launcher is killed. macOS does not have this protection yet.
- A GitHub Actions workflow that checks formatting, runs `go vet` and the tests on Windows, Ubuntu and macOS (the Ubuntu and macOS jobs may fail without blocking), and runs the public-readiness check on Windows.
- Documentation: README, usage guide, architecture, models and licenses, security and antivirus notes, and the first decision record.
- Unit tests, an end-to-end test with a fake llama-server, and documentation tests.
- `llm-wizard`: a third program that opens a page in the browser where a person builds a USB stick step by step (choose the drive, the llama.cpp runtimes and the models, then build). It lists the recent llama.cpp releases and the runtimes each offers, inspects a Hugging Face repository, plans the build without writing anything, downloads and checks everything, copies the `llm-run` programs, checks the finished pack and can resume an interrupted model download. It never formats a drive and writes only inside a `pack` folder in the folder you choose.
- The wizard is a local server that downloads and writes files, so it listens on `127.0.0.1` only, checks the `Host` and `Origin` headers, and requires a random key (in the address after `#k=`, so it is never sent to the server in a request line) on every API call. Requests are strict JSON, and the page is served under a strict Content-Security-Policy. The Hugging Face token is still read only from `HF_TOKEN`.
- Packages `drives` (list drives, describe a folder and its file system and free space), `releases` (the GitHub release list, the runtimes of a release and a recommended release) and `wizard` (the page, its API and the build job), and `hf.Inspect` and `hf.ParseRef` (list the GGUF files of a repository, read a pasted link).
- `llm-wizard --no-browser`, `--port <n>` and, for tests only, `--github-api`, `--hf-base` and `--raw-base`, which accept only plain `http://` addresses on this computer.
- `scripts/build.ps1` also builds `llm-wizard` for every system, into the same folder as `llm-pack` and `llm-run` (18 binaries): the wizard looks for `llm-run` next to itself and in the sibling `<os>-<arch>` folders.
- An end-to-end test of the real `llm-wizard` in `tests/wizard`, against a fake GitHub, license host and Hugging Face: a full build, the key and header checks, one build at a time, cancel and resume.

- On Linux, `llm-run` now ties the model server to itself (parent-death signal), so a killed launcher no longer leaves `llama-server` running.
- On Linux, `llm-pack` detects FAT32 from the mount table and refuses a model of 4 GiB or more.
- The CI workflow also has an experimental macOS job.
- `check-public-ready.ps1` reports `/home/<name>/` paths.
- `llm-run` watches the pack while it runs: if the USB stick or the pack folder stops being readable it prints a message, stops `llama-server` and exits with code 1, and the selector page says that `llm-run` is gone. The check bypasses the system cache only on Linux amd64 and arm64, so on macOS and other processor types the detection may not fire. On Windows, with a simulated removal in a virtual machine, `llama-server.exe` was always gone within 0.2 to 11 seconds; in some tests Windows ended `llm-run.exe` first (exit code 0xC0000006) and no message was shown.
- On a pack the macOS launcher is called `llm-run-macos`, so the Windows, Linux and macOS launchers can share one folder; `llm-wizard` writes that name.
- Windows on ARM: `llm-pack`, `llm-run` and `llm-wizard` are built for `windows/arm64`, and `llm-pack add-vcruntime --arch arm64` copies only `vcruntime140.dll` and `msvcp140.dll`.
- `llm-wizard` has a Visual C++ option, ticked by default, that does what `llm-pack add-vcruntime` does for the Windows runtimes it adds.

### Changed

- The reason shown when the model will run on the CPU now says what is really missing. A graphics card that was found but has no CUDA or Vulkan runtime in the pack is no longer reported as "no usable GPU runtime"; the message says the card was found and that a runtime must be added with `llm-pack add-runtime`. On Windows the selector page also names AMD and Intel display adapters, with the memory size shown as not known; on Linux and macOS only NVIDIA cards are listed.
- `llm-run` serves the model under its pack id (`--alias`), so `/v1/models` no longer shows the path of the model file.
- `llm-run` starts the server with a context of 8192 tokens and one slot unless told otherwise, instead of llama-server's own defaults. In one measurement with a 0.4 GB model, llama-server's defaults used 5.1 GB of RAM and these defaults used 1.6 GB.
- `llm-pack add-hf` now moves the downloaded file into `models/` instead of copying it, so the model is never stored twice and no double disk space is needed. The download lives in `data/tmp` inside the pack, and an interrupted one is kept there so that running the same command again resumes it.
- Downloads of `add-runtime --url` are also kept in `data/tmp` while the command runs.
- New icon (a USB stick whose body is a chat bubble) in the selector and wizard pages and in `docs/images/icon.svg`. The README has five new drawings: the wizard steps, what lives on the stick and on the PC, the speed measurements, the backend choice and a tested / not tested board.
- The tests no longer open a port on every network interface: the check that the wizard refuses a non-loopback listener uses a fake listener (the real socket made the Windows firewall ask about the test program).
- The documentation no longer says that only `.zip` files are supported, or that Linux and macOS packs cannot be built from the official downloads. That path is still untested on a real Linux or macOS machine.

### Fixed

- The `llama-server` program is always made executable after a runtime is unpacked, even when the archive carries no permission bits (found by the first CI run).
- The end-to-end test compared paths that Windows can spell in a short and a long form (for example `RUNNER~1`); it now resolves both before comparing (found by the first CI run).

- Wizard: the system drive showed its warning twice.
- Wizard: a request body with extra data after the JSON object is refused.
- Wizard: a second Ctrl+C quits while a shutdown is still waiting, and a message says what is happening.
- Wizard: a rebuild no longer treats a different local model with the same id and size as already in the pack, nor a registered model whose file is missing.
- Wizard: a pack whose `models`, `licenses`, `bin` or `data` folder is a link is refused.
- Wizard: the page replans after a drive refresh or folder check, stops polling when it loses its permission, and says that `llm-run` is inside the `pack` folder (these page changes were only syntax-checked).
- Linux: read-only mounts (DVDs, images) are no longer offered as destinations.

### Tested

- On 2026-11-29, once, on one Windows PC with the CPU backend: llama.cpp release b12842 (Windows CPU x64 zip, 25 MB) with Qwen3-0.6B Q4_K_M, Nemotron 3 Nano 4B Q4_K_M (2.7 GiB) and Nemotron Nano 9B v2 Q4_K_M (6.1 GiB). Each started in about 5 s with a warm disk cache and answered through the API, at about 106, 25.6 and 9.2 tokens per second, using about 1.6, 3.2 and 7.2 GB of RAM. These are single measurements, not guarantees.
- On 2026-11-29, once: Nemotron 3 Nano 4B called a made-up `get_weather` function through the API and used its result in the answer. One test, one tool, one model.
- On 2026-11-29, once: the same Nemotron 3 Nano 4B file with the Vulkan runtime of release b12842 on the NVIDIA laptop GPU of that PC: about 52.7 tokens/s against 25.6 on the CPU, with about 2.8 GiB of GPU memory in use and the card at 95% load. A single request; the first one included a few seconds of warm-up.
- That Windows CPU zip contains no LICENSE file, and real model repositories on Hugging Face usually have none at their root, so the "no license" warning of `add-hf` is normal.
- On 2026-11-30, once: `llm-wizard` run against the real GitHub and Hugging Face, driven by a script through its API (not by a person in a browser). It built a pack with the Windows CPU runtime and Qwen3-0.6B, and `llm-pack verify` and `llm-run --list` accepted it.

- On 2026-12-04, on one Ubuntu 24.04 machine: `go build`, `go vet` and the tests passed; a pack with the fake server and a made-up model was built, copied to a folder with spaces in its name, verified, started and killed, and no server was left. No real model, USB stick, FAT32 or exFAT volume was used.
- On 2026-12-07, on one x64 Linux virtual machine (Ubuntu 24.04): one real model (Qwen3-0.6B Q8_0) ran on the CPU with llama.cpp b13032, also from a FAT32 disk image, and a pack on an exFAT image standing in for a stick was created, verified and started. Pulling the stick was simulated with a loop device switched to error through device-mapper. No graphics card and no real USB stick.
- On 2026-12-07, on a macOS 26.7.2 arm64 GitHub Actions runner (not a real Mac): `go test ./...` passed, and a pack on an exFAT disk image started and answered. `kill -9` of `llm-run` left `llama-server` running.
- On 2026-12-07, on a Windows 11 ARM64 GitHub Actions runner: llama.cpp b13046 with the `win-cpu-arm64` runtime and Qwen3-0.6B started and answered, and `go test ./...` passed.
- On 2026-12-07, in a clean Windows 11 25H2 virtual machine: without the Visual C++ DLLs `llama-server` did not start; with `add-vcruntime` the pack started and answered. With the Defender rule that blocks untrusted and unsigned processes from USB, `llm-run.exe` gets "Access denied" (event 1121).

### Known limitations

- On 2026-12-09, in a clean Windows 11 virtual machine: pulling the stick was simulated by forcing the volume off (a dismount) while `llm-run` was loading, running or idle, in the page mode and in the terminal mode (about 15 runs). `llama-server.exe` was gone every time, within 0.2 to 11 seconds. In most runs `llm-run` printed the "no longer readable" message and exited with code 1; in the others Windows ended `llm-run.exe` first (exit code 0xC0000006) and no message was shown. A normal Stop exited cleanly.
- Real models were run on Windows (once, on one PC, with the CPU backend and with the Vulkan backend on its NVIDIA laptop GPU) and on Linux in a virtual machine (CPU backend). A physical clean Windows PC, a real USB stick and a real Mac are not tested yet. On 2026-12-23 the CUDA and Vulkan backends were measured on one NVIDIA RTX laptop GPU, and Vulkan on the Intel integrated graphics of the same laptop (see the README). The owner reports that it also worked on an AMD PC with Windows 10 and Windows 11; the card and the results are not recorded here.
- exFAT has no execute permission bit, so starting the programs from an exFAT stick on Linux or macOS may not work (unverified).
- The programs are not code-signed, so Windows may show warnings.
- Partial GPU offload, model conversion and quantization are not supported.
