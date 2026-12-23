# Architecture

This page explains how portable-llm is built and why. It is written for a developer who has never seen the repo. You do not need to know anything about language models to follow it. Every technical term is explained the first time it appears.

If you only want to use the tool, read [docs/usage.md](usage.md) instead. For the reasons behind the choice of Go and llama.cpp, see [docs/decisions/0001-go-and-llama-cpp.md](decisions/0001-go-and-llama-cpp.md).

A note on honesty. Some things in this repo are tested and some are not. Windows is the tested system. The unit tests and the end-to-end test use a fake `llama-server`, not a real one. A real `llama-server` with real models was run once by hand, on one Windows PC with the CPU backend (see "Testing"). This page says so wherever it matters, and the "Testing" section lists what is not covered.

## The big picture

portable-llm has three programs and one folder format.

- A **language model** is a big file of numbers that can continue or answer text. The common file format for models that run on a normal PC is **GGUF** (one `.gguf` file per model).
- **llama.cpp** is an open-source program that can run GGUF models. Its web server program is called `llama-server`. It gives you a chat page in the browser and an HTTP API that follows the same shape as the OpenAI API (so many existing tools can talk to it). In this project `llama-server` is the **runtime**: the program that actually does the work.
- A **pack** is one ordinary folder that holds the model files, the runtime, the license texts and a manifest file called `pack.json`. You can copy the folder to a USB stick and carry it to another PC.
- `llm-pack` is the program that **builds and checks** packs. Source: `src/cmd/llm-pack/`.
- `llm-run` is the program that **starts** a pack. Source: `src/cmd/llm-run/`.
- `llm-wizard` is the program that **builds** a pack for a person who prefers a page in the browser to a command line: it asks for the drive, the runtimes and the models, and then does what a series of `llm-pack` commands would do. Source: `src/cmd/llm-wizard/` and `src/internal/wizard/`. See "The wizard page".

All three programs are written in Go, have no third-party Go dependencies (`go.mod` lists none) and are built as static binaries (one file, nothing else needed) by `scripts/build.ps1`.

The data flow:

```
  you (once, on a PC with internet)           you (anywhere, no install)
  ---------------------------------           --------------------------

  model .gguf file ----+
  (local, or Hugging   |
   Face download)      v
                  +----------+      +-----------------+
  llama.cpp ----->| llm-pack |----->|   pack folder   |   <- copy to a USB stick
  release archive +----------+      |  pack.json      |
                                    |  models/        |
                                    |  bin/<os>/<bk>/ |
                                    |  licenses/      |
                                    |  llm-run(.exe)  |   (you put it here)
                                    +--------+--------+
                                             |
                                             v
                                       +----------+
                                       | llm-run  |  reads pack.json, detects
                                       +----+-----+  the hardware
                                            |
                      no --model/--backend  |  --model or --backend given
                     +----------------------+---------------+
                     v                                      |
          +--------------------+                            |
          |  selector page     |  you pick model,           |
          |  127.0.0.1:<port>  |  backend, port             |
          +---------+----------+                            |
                    |  POST /api/start                      |
                    v                                       v
                +------------------------------------------------+
                | llama-server (child process, from bin/...)     |
                | its caches, temp files and log go to data/     |
                +----------------------+-------------------------+
                                       |
                                       v
                      chat page + OpenAI-style API
                      http://127.0.0.1:<port>/
```

In the diagram, a **child process** is a program that another program starts and keeps an eye on. Here `llm-run` is the parent and `llama-server` is the child.

Three ideas run through the whole design:

1. **The pack is the only contract.** `llm-pack` (and `llm-wizard`, which uses the same packages) writes it, `llm-run` reads it, and they share no state otherwise. The code that reads and writes the format lives in one package, `src/internal/manifest`.
2. **Leave the host PC alone.** Everything the runtime writes goes inside the pack, in a folder called `data/`. See "Keeping the host PC clean".
3. **Treat every input as untrusted.** A pack, an archive and a download can all come from someone else, so paths, sizes and hashes are checked before anything is used. See "Safety measures in the code".

One thing that checking cannot fix: a pack contains a program (`llama-server`). Starting a pack that someone else made runs that program on your PC, exactly like running any downloaded program. The checks stop a damaged or booby-trapped *file layout*. They do not prove that the program inside is the real llama.cpp. `pack.json` records a hash (a short fingerprint of a file, explained in the table below) for each model but not for the runtime files.

## The pack format

### Folder layout

`llm-pack init <packdir>` creates this (function `pack.Init` in `src/internal/pack/init.go`):

```
packdir/
  pack.json          the manifest (an empty but valid one is written by init)
  models/            .gguf files
  licenses/          license texts of the models and of llama.cpp
  bin/               runtimes, one sub-folder per OS and backend
```

Later commands add to it:

- `add-model` and `add-hf` put a file in `models/<file name>.gguf` and, if there is a license, in `licenses/<id>-<license file name>`.
- `add-runtime` extracts the llama.cpp archive (a `.zip` or a `.tar.gz`) into `bin/<os>/<backend>/` (for example `bin/windows/cuda`; Windows, Linux and macOS on ARM go to `bin/<os>-arm64/<backend>`, so both processor types can share a pack) and writes `licenses/llama.cpp-LICENSE.txt`. If the archive keeps `llama-server` in a sub-folder, the `path` in the manifest points to that sub-folder.
- `add-vcruntime` (Windows packs) copies `vcruntime140.dll`, `vcruntime140_1.dll` and `msvcp140.dll` (only the first and the last for arm64 runtimes, and never files of another processor type) next to `llama-server.exe` in that runtime folder and writes `licenses/vcruntime-NOTICE.txt`. `pack.json` does not change.
- You copy the launcher into the pack folder yourself (or `llm-wizard` does): `llm-run.exe` for Windows, `llm-run` for Linux and `llm-run-macos` for macOS, so the three can sit in one pack. The build output under `dist/darwin-*` keeps the name `llm-run`; only the name written to the pack changes. With no `--pack` option, `llm-run` treats the folder that holds its own executable as the pack (`packRoot` in `src/cmd/llm-run/main.go`, which also resolves symbolic links first). A **symbolic link** is a special file that is only a shortcut pointing to another file or folder.
- `llm-run` creates `data/` the first time it starts a model. `llm-pack` also uses `data/` for short-lived temporary work (staging and resumable downloads). It removes that work when a command succeeds. `data/tmp` is also where `llm-run` points the temporary folder of the server. An interrupted `add-hf` download is the exception to the clean-up: it is kept in `data/tmp/hf-<name>-<hash>` so that running the same command again resumes it.

### pack.json

`pack.json` is plain JSON. Here is a complete example. The sizes and hashes are made up so the example fits on screen; the field names and the shape are real.

```json
{
  "format_version": 1,
  "models": [
    {
      "id": "qwen3-0.6b-q4_k_m",
      "path": "models/Qwen3-0.6B-Q4_K_M.gguf",
      "size": 123456789,
      "sha256": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      "license_file": "licenses/qwen3-0.6b-q4_k_m-LICENSE",
      "source": "hf:unsloth/Qwen3-0.6B-GGUF/Qwen3-0.6B-Q4_K_M.gguf"
    }
  ],
  "runtimes": [
    {
      "os": "windows",
      "arch": "amd64",
      "backend": "cpu",
      "path": "bin/windows/cpu",
      "version": "b12839",
      "license_file": "licenses/llama.cpp-LICENSE.txt"
    },
    {
      "os": "windows",
      "arch": "amd64",
      "backend": "cuda",
      "path": "bin/windows/cuda",
      "version": "b12839",
      "license_file": "licenses/llama.cpp-LICENSE.txt"
    }
  ]
}
```

The types are in `src/internal/manifest/manifest.go` (`Manifest`, `Model`, `Runtime`). Field by field:

| Field | Meaning |
|---|---|
| `format_version` | Always `1` today (`manifest.FormatVersion`). Required. |
| `models[].id` | Short unique name you use to pick the model. Derived from the file name by `deriveID` in `src/internal/pack/model.go` when you do not give one (lower-case, `.gguf` removed, odd characters turned into `-`). |
| `models[].path` | The `.gguf` file, relative to the pack folder. |
| `models[].size` | File size in bytes. The launcher compares it with the real file every time. |
| `models[].sha256` | SHA-256 of the file, 64 lower-case hex characters. A **hash** is a short fingerprint of a file: if one byte changes, the fingerprint changes. |
| `models[].license_file` | Optional. Path of the model's license text inside the pack. |
| `models[].source` | Optional, free text. `local` for a file you added from disk, `hf:<repo>/<file>` for a Hugging Face download. It is not validated and not used by any logic. |
| `runtimes[].os` | `windows`, `linux` or `macos`. |
| `runtimes[].arch` | `amd64` or `arm64`. |
| `runtimes[].backend` | `cpu`, `cuda` or `vulkan`. A **backend** is the kind of hardware that does the math. `cpu` is the main processor and works everywhere. `cuda` is NVIDIA's technology for its graphics cards. `vulkan` is a graphics interface that many NVIDIA, AMD and Intel cards support. |
| `runtimes[].path` | The folder that holds `llama-server` (or `llama-server.exe` on Windows), relative to the pack folder. |
| `runtimes[].version` | Optional. The llama.cpp release the build comes from. Free text as far as the manifest is concerned (`add-runtime` limits it to letters, digits and `. _ + -`, at most 64 characters). |
| `runtimes[].license_file` | Optional. Path of the llama.cpp license text inside the pack. |

### What the manifest package really enforces

`Manifest.Validate()` returns the first problem it finds. These are all the rules:

- `format_version` must be exactly `1`. A bigger number gets a message telling you to update the tool; any other number is "unsupported".
- Each model:
  - `id` must match `^[A-Za-z0-9][A-Za-z0-9._-]*$` (starts with a letter or digit, then letters, digits, `.`, `_`, `-`) and must be unique in the pack.
  - `path` must pass `ValidRelPath` (below).
  - `size` must be greater than zero.
  - `sha256` must be exactly 64 lower-case hex characters.
  - `license_file`, when present, must pass `ValidRelPath`.
- Each runtime:
  - `os`, `arch` and `backend` must be in the lists above.
  - The combination `os/arch/backend` must be unique.
  - `path` and `license_file` (when present) must pass `ValidRelPath`.
- `ValidRelPath` rejects: an empty path, any backslash, any colon, a path that is not valid under Go's `fs.ValidPath` (which rules out a leading `/`, empty elements such as `a//b`, and `.` or `..` elements), and the bare path `.`.

Other rules in the same file:

- `manifest.Read` refuses unknown fields (so a typo like `"sha265"` is an error, not silently ignored) and refuses extra data after the closing brace.
- A missing `models` or `runtimes` list is treated as empty. An empty list is valid, so a freshly initialised pack passes.
- `manifest.Save` validates before writing, writes to a temporary file in the pack folder (`pack.json.tmp-*`) and renames it over `pack.json`, so a crash never leaves half a file.

What the manifest package does **not** check: that the files exist, that sizes and hashes match, that a path does not go through a symbolic link. Those are different jobs. `llm-pack verify` checks the files. The launcher (`src/internal/launch/pack.go`) checks size, runtime presence and symbolic links at start-up.

Two related rules live in the `runtime` package, not in the manifest: `runtime.Add` refuses to put two different architectures in the same `bin/<os>/<backend>/` folder (use a second pack instead), and it refuses a folder that already has files in it but is not a registered runtime.

### Why paths are relative with forward slashes

- **A pack moves.** The same stick is `E:\pack` on one PC, `F:\pack` on the next and `/media/me/stick/pack` on a Linux laptop. An absolute path would be wrong on every machine except the one that wrote it.
- **One spelling works everywhere.** Backslash is a folder separator on Windows but an ordinary character on Linux. Forward slashes are accepted by Windows too, so the manifest uses them and the code converts with `filepath.FromSlash` when it touches the disk.
- **A manifest is input from someone else.** If `path` could be `../../Windows/something.exe`, `C:\other\llama-server.exe` or `a.txt:stream`, a crafted `pack.json` could make the launcher run or read files outside the pack. Banning `..`, drive letters, colons and backslashes in the manifest removes that whole class of trick before any file is opened. The launcher then adds a second check, `packPath` in `src/internal/launch/pack.go`, which follows symbolic links and refuses a result that lands outside the pack.

## The packages

All of these are under `src/internal/`. Go's `internal` rule means nothing outside this module can import them. Dependencies between them are simple and have no cycles:

```
manifest   (standard library only)
hf         (standard library only)
hw         -> sysarch
drives     (standard library only)
releases   (standard library only)
webfont    (standard library only)
sysarch    (standard library only)
pack       -> manifest
runtime    -> manifest
vcruntime  -> manifest
launch     -> manifest, sysarch
selector   -> hw, launch, manifest, webfont
diskformat -> drives
wizard     -> diskformat, drives, hf, manifest, pack, releases, runtime, selector, vcruntime, webfont

cmd/llm-pack   -> hf, manifest, pack, runtime, vcruntime
cmd/llm-run    -> hw, launch, manifest, selector
cmd/llm-wizard -> hf, releases, wizard
```

(`runtime` here is `src/internal/runtime`, the llama.cpp runtime handling. It is imported as `llmruntime` in `llm-pack` so it does not clash with Go's own `runtime` package. `vcruntime` is a different thing: it handles the Microsoft Visual C++ DLLs.)

### manifest

- **What it does.** Defines the `pack.json` types and the rules above. Functions to jump to: `New`, `Validate`, `ValidRelPath`, `FindModel`, `FindRuntime`, `Read`, `Load`, `Save`.
- **Depends on.** Only the Go standard library.
- **Deliberately does not.** Touch model files, hash anything, follow symbolic links or know about hardware. It describes a pack; it never looks inside one.

### pack

- **What it does.** Creates the folder layout (`Init`) and adds a model file to a pack (`AddModel` in `model.go`). By default `AddModel` copies the file through a `.part` temporary file in `models/`, hashing while it copies, flushes it to disk, reads the copy back to check size and SHA-256, and only then renames it into place and registers it in `pack.json`. With `Move` (used by `add-hf`) it renames the source into `models/` instead of copying it, trusting the SHA-256 the caller already computed (`KnownSHA256`); if the rename is not possible (another drive) it falls back to the verified copy, and if a later step fails the file is moved back. On any failure it removes what it created. It also guards against FAT32 (see below).
- **Depends on.** `manifest`.
- **Deliberately does not.** Download anything, run anything, or accept anything that does not end in `.gguf`. It does not parse the inside of the GGUF file: any non-empty file named `*.gguf` is accepted, so a damaged or fake model is not detected at this stage. If a file with the same name is already in `models/` but not in the manifest, it is reused only if it is byte-identical to the source (`adoptExisting`); otherwise it refuses.
- **Platform files.** `fsinfo_windows.go` asks Windows for the file system type of the drive through the `GetVolumeInformationW` system call. `fsinfo_linux.go` reads `/proc/mounts` (a FUSE volume reports no real type, so it counts as unknown). `fsinfo_other.go` returns an empty string, so on macOS the FAT32 guard does nothing.

### hf

- **What it does.** Downloads one file from a Hugging Face repository (`Download`) and fetches the repository's license text (`FetchLicense`, which tries `LICENSE`, `LICENSE.md`, `LICENSE.txt` at the repo root, in that order). Downloads go to `<file>.part` first and **resume** with an HTTP `Range` request if a `.part` file is already there. The file is renamed to its final name only after its SHA-256 matched the one you passed (`--sha256`) or, if you passed none, the `X-Linked-ETag` header that Hugging Face sends (`attempt`, `verifyAndPublish`).
- **Depends on.** Only the standard library.
- **Also does (for the wizard).** `Inspect` lists the GGUF files of one repository without downloading any model data: for each file the exact size, the SHA-256 that Hugging Face announces, and whether it is one part of a split model (`name-00001-of-00003.gguf`), plus the license named on the model card and whether the repository is gated or private. It reads the model page data and the recursive file tree (up to 50 pages, each at most 8 MiB, and never follows a next-page link to another host). `ParseRef` turns what a person pasted (`user/repo`, a model page link, a `/tree/` link or a file link) into a repository and an optional file, and refuses anything that is not a `https://huggingface.co` model address.
- **Deliberately does not.** Search repositories, pick a file for you, or store a token. The token comes only from the `HF_TOKEN` environment variable (`TokenFromEnv`). If neither `--sha256` nor `X-Linked-ETag` is available, the download is not checked against anything: it is only counted against the announced size.

### runtime

- **What it does.** `Add` (in `add.go`) takes an official llama.cpp release archive, plus optional extra archives (for CUDA builds, the separate zip with NVIDIA's runtime DLL files; this is what `--extra-archive` is for), and installs it in `bin/<os>/<backend>/`. Each archive may be a `.zip` or a `.tar.gz`: the format is detected from the first bytes of the file, not from its name (`detectKind`). It extracts into a staging folder under `data/`, finds `llama-server`, finds or accepts a license, and only then swaps the staged folder into place and updates `pack.json`. If any step fails, an undo list puts everything back as it was (`undoStack`). `extract.go` does the careful unzipping and `extract_tar.go` the equally careful `.tar.gz` extraction. `fetch.go` has `FetchArchive`, which downloads an archive for `--url` and saves its bytes as they are.
- **Depends on.** `manifest`.
- **Deliberately does not.** Download llama.cpp for you unless you give a URL, choose the right archive for you, or read any format other than `.zip` and `.tar.gz`. `FetchArchive` has no resume. It does not fetch a missing license itself: that is done in `cmdAddRuntime` (see below).

### vcruntime

- **What it does.** `Add` (in `vcruntime.go`) copies the Visual C++ runtime DLLs (the three of `RequiredDLLs` for x64, only `vcruntime140.dll` and `msvcp140.dll` for arm64) into the folder of the pack's `windows/<arch>/<backend>` runtime, next to `llama-server.exe`, and writes `licenses/vcruntime-NOTICE.txt`. The source is the `System32` folder of the PC that builds the pack (read from the `SystemRoot` variable) or the folder given with `--from`. It reads and checks every source file before it writes anything (a regular file, 10 KiB to 8 MiB, starting with `MZ`, with a valid PE header whose processor type is the one of the runtime; files of another processor type are never copied), writes each file through a temporary name and a rename, and on a failure removes what it created and puts back what it replaced.
- **Depends on.** `manifest`.
- **Deliberately does not.** Change `pack.json`, check a digital signature, or download anything. The DLLs belong to Microsoft and keep Microsoft's terms; the notice file says so.

### hw

- **What it does.** Looks at the PC (`Detect`) and picks a backend (`Choose`, `Fallbacks`). Detection gathers: OS and architecture, total RAM, GPUs with their video memory (**VRAM**, the memory on the graphics card) from `nvidia-smi` (on Windows, also the names of the other display adapters, from a PowerShell query), and whether a Vulkan loader library exists. Every contact with the real system goes through the `Probes` struct, so tests can replace it with fakes. See "Choosing a backend".
- **Depends on.** Only the standard library. RAM comes from `GlobalMemoryStatusEx` on Windows (`ram_windows.go`), `/proc/meminfo` on Linux (`ram_linux.go`) and `sysctl -n hw.memsize` on macOS (`ram_darwin.go`); other systems report 0 ("unknown").
- **Deliberately does not.** Fail. `Detect` never returns an error: whatever it cannot find is left empty. It also does not measure free VRAM (only total), does not measure the memory of AMD or Intel cards (`Info.GPUs` is filled from `nvidia-smi` output; on Windows the other real display adapters are added by name with memory 0, and on Linux and macOS a PC with only such a card has an empty GPU list), and does not detect Apple's Metal.

### launch

- **What it does.** Starts `llama-server` from a pack and waits until it is ready (`Start` in `launch.go`). It loads and validates the manifest, picks the model and runtime, checks the model file and runtime folder (`pack.go`), builds the isolated environment (`env.go`), picks or checks the port, opens the log file, starts the child process and polls its `/health` page until it answers 200. It returns a `Server` with `Stop` and `Wait`. On failure it kills the process and returns the last 20 lines of the log (`logTail`) in the error.
- **Command line it builds** (`buildArgs`): `-m <model path> --alias <model id> --host <host> --port <port>`, then `--n-gpu-layers <n>` only when the backend is not `cpu` and the layer count is not 0 or was given with `--gpu-layers`, then `--threads <n>` when given, then `-c <size>` (the context size: `Options.CtxSize`, or `DefaultCtxSize` = 8192 when it is 0), then `-np 1` (one slot), then `--jinja`, then any extra arguments. A `-c` or `--ctx-size`, or a `-np` or `--parallel`, in the extra arguments replaces the default. The alias makes the API show the pack id instead of the path of the model file. The limits exist because, without them, `llama-server` sizes its memory from the model: in one measurement a 0.4 GB model used 5.1 GB of RAM that way and 1.6 GB with these defaults. The working directory of the child is the runtime folder, so the DLLs next to `llama-server.exe` are found.
- **Depends on.** `manifest`.
- **Deliberately does not.** Choose a backend (it is told which one), serve any page itself, or restart a crashed server. `llm-run` never sets the host, so the server always listens on `127.0.0.1` (this PC only); `Options.Host` exists for tests and future use. The launcher does not hash the model by default: `Options.VerifyHash` exists, but nothing in `llm-run` sets it, so at start-up only the file size is compared. A full hash check is what `llm-pack verify` is for.
- **Platform files.** `proc_windows.go` stops the process by killing it (console programs have no polite stop on Windows). It also holds `bindToLauncher`: right after the child starts, the child is put in a Windows **job object** (a group of processes) that is set to kill its members when the job closes. The job handle is never closed while `llm-run` runs, so Windows closes it when `llm-run` ends, however it ends, and the server dies with it. If the job cannot be created, nothing else changes and `Stop` still works. `proc_linux.go` sets the parent-death signal (`Pdeathsig`) and starts and waits for the server from one goroutine locked to its thread, because Linux sends that signal when the starting thread ends. `proc_unix.go` (macOS and others) has no such protection. Both send SIGTERM (the standard Linux and macOS "please stop now" signal to a program) and `Stop` kills it if it is still alive after 5 seconds (`stopGrace`).
- **Watching the pack.** `watch.go` has `Watch`: about every 2 seconds (`DefaultWatchInterval`) it calls `ReadPack`, which really reads a few bytes of `pack.json` (on Linux it first drops the cached pages of the file with `posix_fadvise`, otherwise the read would come from memory). After two failures in a row (`lostAfter`) it calls the `onLost` function once. A read that returns an error is a failure; a read that does not answer is taken as the stick being gone only after about 15 seconds without any answer (`DefaultStuckTimeout`), so a slow, busy stick does not stop a healthy model. `llm-run` uses it in the page mode and in the terminal mode: `onLost` prints `LostMessage` ("The USB stick or pack folder is no longer readable..."), stops `llama-server` and the program exits with code 1. On Linux (amd64 and arm64), `pin_linux_64.go` (`PinExecutable`) reads every page of the program's own file and asks the kernel to keep it in memory at start, best effort. Before this change, a pulled stick made `llm-run` die with `SIGBUS` and a goroutine dump (measured with a loop device switched to error through device-mapper). With the change, the same simulated stick gave no `SIGBUS` dump and a clear message, in the page mode (idle and while the model loads) and in the terminal mode (idle), with no `llama-server` left and the stick unmounting correctly. The terminal mode while the model loads was not tested. `pin_other.go` does nothing (every other system and processor type). The watcher is compiled for Windows and macOS too, but the cached pages of `pack.json` are dropped only on Linux amd64 and arm64 (`posix_fadvise` with `DONTNEED`). On macOS and other Linux processor types the read may be served from the system cache, so detection may not fire when the stick is pulled; pulling the stick has not been tried there. On Windows it was tested the same way, with a simulated removal in a virtual machine (forced dismount): `llama-server.exe` was always gone within 0.2 to 11 seconds; usually the message and exit code 1, sometimes Windows ended `llm-run.exe` first (exit code 0xC0000006) with no message.

### selector

- **What it does.** Runs the small local web page where you choose model, backend and port, and starts the server when you press Start (`Run` in `selector.go`). The page files (`index.html`, `app.js`, `style.css`) are embedded in the program with `go:embed`, so there is nothing to install. `browser.go` opens the page in your default browser (`rundll32` on Windows, `open` on macOS, `xdg-open` elsewhere), started without a shell so the address is never interpreted as a command.
- **Depends on.** `hw`, `launch`, `manifest`.
- **Deliberately does not.** Offer any setting beyond model, backend and port in the page (the context size comes from the `--ctx` option of `llm-run`, passed in as `Options.CtxSize`), change a model while one is running (one start per run: to switch, stop `llm-run` and start it again), listen on anything but `127.0.0.1`, or load anything from the internet (a test checks that the page has no external references).

### drives

- **What it does.** Lists the places a pack could go (`List`, with `Probes` for the real system) and describes a folder (`Describe`): the file system, the size and the free space of the volume that holds it, and whether it exists. A `Drive` carries its path, label, file system, size, free space, whether it is removable (a USB stick) and whether it holds the operating system. The list puts removable drives first and the system drive last. On Windows it comes from a PowerShell volume query (`powershell.go`), on Linux from `/proc/mounts` (`mounts.go`) with `df` (`df.go`) and on macOS from `df`; the free-space and file-system calls for one folder are in the `describe_*.go` and `fsname_*.go` files.
- **Depends on.** Only the standard library. Every contact with the real system goes through `Probes`, so tests replace it with fakes.
- **Deliberately does not.** Format, mount or write anything. A path that does not exist is not an error for `Describe`: it answers `Exists` false.

### diskformat

- **What it does.** Formats a removable drive for the wizard (Windows only). `Check` decides whether a request may be carried out: the system must be Windows, the file system exFAT or NTFS, the name at most 11 letters, digits, spaces, `-` or `_`, the typed confirmation must be the drive letter, and the drive must be in a fresh list, removable, not the system drive, not a drive that holds a path the wizard is using, and still the drive the person was shown (same size, name and file system). `Script` builds the PowerShell program (passed with `-EncodedCommand`, so no quoting can go wrong) that runs `Format-Volume` directly when the wizard is already administrator and otherwise starts one elevated PowerShell, so Windows shows its own permission prompt. That elevated command checks once more that the volume is removable, has the size that was shown and is not on the boot or system disk. `Run` runs it with a 5-minute limit.
- **Depends on.** `drives`.
- **Deliberately does not.** Work on Linux or macOS, create FAT32, change a partition table, touch any other drive, or format without the typed letter. If the 5 minutes pass, the wizard stops waiting but cannot stop an elevated format that is still running: it says so.

### releases

- **What it does.** Asks the GitHub API for the most recent llama.cpp releases (`List`, newest first, drafts skipped, at most 30), turns each release's files into the runtimes it offers (`Targets`: Windows, Linux and macOS, CPU, Vulkan and CUDA, with a plain-English label, a note and the extra archives a CUDA build needs) and suggests one release (`Recommend`: the newest that is at least 24 hours old and has a Windows CPU build). It reads the SHA-256 that GitHub publishes for each file (`Asset.SHA256`), and `Target.Verified` is true only when every file of the target has one.
- **Depends on.** Only the standard library.
- **Deliberately does not.** Download any file, send an access token (the public API is enough) or follow a redirect from https to plain http. An answer larger than 16 MiB is refused, and a 403 or 429 is worded as GitHub's temporary request limit.

### wizard

- **What it does.** Serves the `llm-wizard` page and the API behind it, and runs the build. `Run` (in `wizard.go`) listens on `127.0.0.1`, prints the address and waits. `plan.go` validates a request and works out what a build would do without writing anything. `job.go` runs the build in the background, one at a time: it creates the pack with `pack.Init`, downloads and adds each runtime with `runtime.FetchArchive` and `runtime.Add`, copies the Visual C++ files with `vcruntime.Add`, downloads or copies each model with `hf.Download` and `pack.AddModel`, copies the `llm-run` programs, and checks the finished pack like `llm-pack verify`. The page files (`index.html`, `app.js`, `style.css`) are embedded with `go:embed`. See "The wizard page".
- **Depends on.** `drives`, `hf`, `manifest`, `pack`, `releases`, `runtime`, `selector` (only for opening the browser) and `vcruntime`.
- **Deliberately does not.** Format a drive unless the person presses the optional "Format a drive..." button (Windows only, handled by `format.go` with the `diskformat` package, and refused while a build runs), write outside the `pack` folder it creates inside the folder you chose, accept a release, runtime or Hugging Face file that it did not list itself in the same session, or remove anything from a pack that already exists. The Hugging Face token is only read from the environment.

### The three programs

Not packages, but you will meet them first:

- `src/cmd/llm-pack/main.go` parses the subcommands: `init`, `add-model`, `add-hf`, `add-runtime`, `add-vcruntime`, `list`, `verify`, `help`. `commands.go` has one function per subcommand (`cmdInit`, `cmdAddModel`, `cmdAddHF`, `cmdList`, `cmdVerify`); `cmdAddRuntime` and `cmdAddVCRuntime` are in `runtimecmd.go`. `progress.go` prints plain progress lines at most every 500 ms. Exit codes: 0 success, 1 failure or `verify` found problems, 2 usage error.
- `src/cmd/llm-run/main.go` has three modes. With no `--model` or `--backend` it runs the selector page (`interactive`). With `--model` and/or `--backend` it skips the page and starts the server directly (`direct`), picking the backend with `hw.Choose` if you gave none. With `--list` it prints the models and backends and exits (`list`). `--ctx <n>` (at least 256) sets the context size in both of the first two modes. Exit codes: 0 success, 1 failure (including a pack that is no longer readable), 2 usage error, 130 interrupted.
- `src/cmd/llm-wizard/main.go` is thin: it parses `--no-browser`, `--port` and the three test-only options, prints what the program is and `Press Ctrl+C to stop.`, and calls `wizard.Run`, which prints the address. Ctrl+C cancels the context, which cancels a running build before the server stops. Exit codes: 0 after a normal stop, 1 failure, 2 usage error, 130 when interrupted and the stop did not finish cleanly. The test-only options (`--github-api`, `--hf-base`, `--raw-base`) replace GitHub, Hugging Face and the host of the llama.cpp license; they accept only plain `http://` addresses on `127.0.0.1`, `[::1]` or `localhost`, so a Hugging Face token can never be sent to another machine through them.

Two details in `llm-pack` worth knowing:

- `AddModelOptions.Context` and `runtime.AddOptions.Context` let a cancel stop a model copy, a runtime download or an extraction, including right before the entry is registered; the partial files are removed as after any other failure. `pack.CheckFits` (`fits.go`) lets `add-hf` refuse a file too big for FAT32 before downloading it.
- `hfWorkDir` names its working folder `data/tmp/hf-<repo and file>-<hash of repo, revision and file>`. The name depends only on those three values, so running the same command again finds the interrupted download and resumes it. The folder is inside the pack, on the same drive as `models/`, so the finished download is renamed into place (`AddModelOptions.Move`) instead of copied. `data/tmp` and `data` are removed afterwards only when this command created them and they are empty (`packTemp.release`).
- `cmdAddRuntime` also handles a missing license. When `llmruntime.Add` fails with "contains no LICENSE file", no `--license` was given, and the `--url` address has the form `https://github.com/ggml-org/llama.cpp/releases/download/<tag>/<file>`, it downloads `<tag>/LICENSE` from `raw.githubusercontent.com/ggml-org/llama.cpp` (at most 1 MiB, plain text only, never a redirect from https to http), says so on screen, and calls `Add` again with that file. For any other address, or when the download fails, the command stops with a message that asks for `--license`. Only the tag, which must match `^[A-Za-z0-9][A-Za-z0-9._-]*$`, goes into the license address.

## Keeping the host PC clean

The goal is that running a pack leaves nothing behind on the PC, so you can plug in a stick at a friend's house or a library and leave no traces in their user folders.

`launch.Start` builds the child's environment with `IsolatedEnv` (`src/internal/launch/env.go`). An **environment variable** is a named setting that a program inherits from the program that started it; many programs look in them to decide where to put temporary files and caches. The launcher replaces these 13 variables so that all of them point inside `<pack>/data/`:

| Variable(s) | Points to |
|---|---|
| `TEMP`, `TMP`, `TMPDIR` | `data/tmp` |
| `HOME`, `USERPROFILE`, `XDG_DATA_HOME` | `data/home` |
| `APPDATA`, `XDG_CONFIG_HOME` | `data/config` |
| `LOCALAPPDATA`, `XDG_CACHE_HOME` | `data/cache` |
| `LLAMA_CACHE` | `data/cache/llama` |
| `HF_HOME` | `data/cache/huggingface` |
| `HF_HUB_CACHE` | `data/cache/huggingface/hub` |

Details of how it works:

- Names are compared without regard to case, because Windows treats `Temp` and `TEMP` as the same variable. A replaced variable is replaced, never duplicated.
- Every other variable (`PATH`, `SystemRoot`, ...) is passed through unchanged. The program needs them to find system libraries.
- `HF_TOKEN` and `HUGGING_FACE_HUB_TOKEN` are removed from what the child inherits. `llama-server` never needs them, and this way a token in your shell cannot leak into the child.
- `prepareDataDir` creates all these folders, plus `data/logs`, before the start. It **refuses** to continue if `data` is a symbolic link, because a link could send the "inside the pack" data somewhere else.
- The normal output and the error output of the server (called stdout and stderr) are appended to `data/logs/llama-server.log`, with a separator line per start. The same text is copied to the terminal when a program passes writers.
- The server is started with the runtime folder as its working directory.

What this **cannot** control:

- **What the server program does on its own.** The redirection only works for programs that honour these variables. A Windows program can ask the operating system for a known folder directly instead of reading `LOCALAPPDATA`, and then it writes to the real user profile. This has not been checked for the real `llama-server` with real drivers (see "Testing").
- **GPU drivers.** A driver can keep its own shader cache (compiled GPU programs) in a place it chooses. Not verified either way.
- **The browser.** The chat page and the selector page run in your browser on the host PC. Whatever the browser keeps (history, cache, anything the chat page stores) lives in the browser's profile on that PC, not in the pack. The exception is the profile `llm-run` creates only when `--stick-browser` is given: `internal/browser` then starts Chrome, Brave or Chromium (never Edge, which signs a new profile in with the Windows account of the PC; looked up in the usual install folders on Windows and macOS, and on the PATH on Linux, skipping Snap packages) with `--user-data-dir=<pack>/data/browser`, `--no-first-run` and `--no-default-browser-check`, so the chat list (stored per host and port, hence the fixed `launch.PreferredPort` 18420) stays on the stick. `browser.CheckProfile` reads the profile's settings files first and refuses to use it if it holds an account or has had sync turned on. With no suitable browser, an unusable profile, or when `data/browser` cannot be made, it falls back to the system opener. Without `--stick-browser`, nothing is written to the stick. The profile is closed only when the user closes the window, so removing the stick first can leave it dirty.
- **The operating system.** Windows may record recently used files, crash dumps and event log entries; an antivirus program may scan and remember the binaries. See [docs/security-and-antivirus.md](security-and-antivirus.md).
- **RAM and the network port.** While the server runs it uses memory and a local TCP port on the PC. Both go away when it stops.
- **Stopping with a hard kill.** On Windows, if `llm-run` is killed instead of stopped with Ctrl+C, the job object (see `launch`) takes `llama-server` down with it, and the end-to-end test checks this. On Linux the parent-death signal does the same. On macOS there is no such protection, so a killed `llm-run` may leave `llama-server` running. The end-to-end test still has code to clean up a leftover server.

## Choosing a backend

The code is in `src/internal/hw/choose.go`. Two things are decided: which runtime to use, and how many layers to put on the GPU. A model is made of many **layers**; "offloading" layers to the GPU means the graphics card computes those layers instead of the CPU.

### Inputs

`Choose(info Info, available []string, modelSize int64) Choice`:

- `info` is what `hw.Detect` found.
- `available` is the list of backends the pack ships for this OS and architecture.
- `modelSize` is the size of the model file in bytes.

The result `Choice` has `Backend` (`cuda`, `vulkan`, `cpu`, or empty if the pack has nothing usable), `GPULayers` (`-1` means "everything", `0` means "none") and a one-sentence `Reason` that is shown to the user.

### Rule 1: pick the runtime

The first line that is true wins:

1. NVIDIA tools work (`nvidia-smi` ran and listed at least one GPU) **and** the pack has a `cuda` runtime: use `cuda`.
2. A Vulkan loader library was found, **or** any GPU was listed (an NVIDIA one, or on Windows an AMD or Intel one listed by name), **and** the pack has a `vulkan` runtime: use `vulkan`.
3. The pack has a `cpu` runtime: use `cpu`.
4. Otherwise use the first runtime in the list, and say so in the reason ("The pack has no CPU runtime..."). This case is possible because a pack may contain only a `cuda` runtime.

If `available` is empty, `Backend` is empty and the reason tells you to add a runtime with the pack tool.

How detection finds things (`hw.go`):

- NVIDIA: it runs `nvidia-smi --query-gpu=name,memory.total --format=csv,noheader,nounits`, with a 15-second limit and error output discarded. The output is parsed line by line; blank or malformed lines are skipped. Memory is reported in MiB and converted to bytes.
- Other display adapters, on Windows only: it runs `powershell` with `Get-CimInstance Win32_VideoController`, which prints each adapter name as base64 of its UTF-8 bytes (so accents survive the console code page). Virtual and generic adapters are skipped, and a card that `nvidia-smi` already listed is not added twice. The memory this query reports is not used (it is wrong above 4 GiB), so these adapters have no memory figure.
- Vulkan on Windows: does `System32\vulkan-1.dll` exist under `%SystemRoot%` (default `C:\Windows`)?
- Vulkan on Linux: does `libvulkan.so.1` exist in one of four fixed places (`/usr/lib/x86_64-linux-gnu`, `/usr/lib64`, `/usr/lib`, `/usr/lib/aarch64-linux-gnu`)?
- Vulkan on macOS: always reported as not found.

### Rule 2: decide how much goes on the GPU

This only applies when rule 1 picked something other than `cpu`:

- **GPU memory unknown (0 bytes).** `GPULayers` is 0: the launcher asks for no GPU offload. The `cuda` or `vulkan` runtime is still the one that gets started. The reason says "GPU memory could not be measured".
- **The model fits.** "Fits" means the biggest GPU's memory is at least the model size plus 20% (`needed()` computes `size + size/5`; the extra 20% is headroom for the working memory the model needs while it answers, called the KV cache). Then `GPULayers` is `-1`: everything on the GPU.
- **It does not fit.** `GPULayers` is 0. The reason says that no GPU layer count is requested and that `llama-server` decides.

Worked example. A 2.7 GB model needs about 3.24 GB. A card with 4 GB of VRAM passes (everything goes to the GPU). A card with 3 GB does not pass, even though the file itself is smaller than 3 GB: the launcher then asks for no GPU offload (and the `cuda` or `vulkan` runtime is still the one started). What the real `llama-server` does then is unverified, as the next point says.

Things that follow from the code, and are easy to miss:

- With 0 layers, the launcher passes **no** `--n-gpu-layers` option at all (`buildArgs`). What `llama-server` then does by itself depends on its own default, which this repo does not control or check. The `Reason` text says so (no GPU layer count is requested, `llama-server` decides); the real behaviour on real hardware has not been verified.
- Because only `nvidia-smi` reports memory, an AMD or Intel graphics card on the `vulkan` backend has no memory figure (on Windows it is listed by name, elsewhere not at all), so it always lands in the "memory unknown" case today and the launcher asks for no offload. An NVIDIA card running the `vulkan` runtime does get a memory figure.
- Only the biggest single GPU is considered. Memory is never added up across cards.
- The launcher asks `Choose` again for the backend you actually picked (`hw.Choose(info, []string{backend}, size)` in `selector.validate` and in `llm-run`'s `direct`). So if you override the recommendation and pick `vulkan` on an NVIDIA PC, the layer count is computed for `vulkan`.

### Fallbacks

```go
func Fallbacks(first string, available []string) []string
```

The preference order is `cuda`, `vulkan`, `cpu` (`backendOrder`). `Fallbacks` starts at `first` in that order, drops what the pack does not have, and returns the rest. `cpu`, when present, is always last. An unknown `first` starts from the beginning. For example, `Fallbacks("vulkan", ["cpu", "cuda", "vulkan"])` returns `["vulkan", "cpu"]`.

How it is really used: only `selector.Backends` calls it, as `hw.Fallbacks("cuda", found)`, to sort the pack's backends fastest first for the drop-down list in the page and for `llm-run --list`. There is **no automatic retry**: if a `cuda` start fails (for example because the NVIDIA driver is too old), the launcher reports the error with the log tail and stops. You then pick `vulkan` or `cpu` yourself. The CPU "fallback" in the current code is therefore a recommendation made before the start, not a recovery after a failure.

## The selector page

`selector.Run` listens on `127.0.0.1` only, on the port in `Options.Port` (0 picks a free one; `llm-run` never sets it, so it is always a free port). It prints the address, tries to open the browser and then waits. It returns when you press Ctrl+C, when the page server fails, or when the started `llama-server` exits on its own (reported as an error). On the way out it cancels a start that is still running and stops the server it started.

Routes (`handler` in `selector.go`):

| Route | What it does |
|---|---|
| `GET /` | The page (`index.html`). |
| `GET /app.js` | The page's script. |
| `GET /style.css` | The page's style. |
| `GET /api/options` | JSON: the pack's models (with size and a per-model recommendation), the backends in preferred order, an overall recommendation, and the detected hardware. |
| `POST /api/start` | Body `{"model": "...", "backend": "...", "port": 0}`. Validates, starts `llama-server`, waits until it is healthy, answers `{"url": "http://127.0.0.1:<port>/"}`. The page then sends your browser to that address, which is `llama-server`'s own chat page. |
| `GET /api/ping` | Answers `{"ok": true}`. The page asks it about every 2 seconds. After two failed asks in a row it shows "llm-run is no longer running..." and disables Start, Stop and Open chat, which also covers a closed terminal window. |
| `POST /api/stop` | Stops the running model server (if any) and then `llm-run` itself. Answers `{"stopped": true}`, or 500 with the error text if the server could not be stopped. The page then reports that `llm-run` is gone. |

Answers to `POST /api/start`: 200 success, 400 invalid request, 403 blocked by the checks below, 409 a model is already running or starting, 500 the server failed to start (the error text includes the log tail), 503 `llm-run` is shutting down. The wait for the model to load is up to 5 minutes (`healthTimeout`).

Validation (`validate`): the model id must be in the pack; the backend must be one the pack ships for this OS and architecture; the port must be 0 (free port) or from 1024 to 65535, and must not be the port the page itself uses. Ports below 1024 are reserved for system services on many systems, so they are refused. The JSON body is limited to 4 KiB, unknown fields are rejected, and trailing data is rejected.

### Why the Host-header and Content-Type checks exist

Anything that listens on `127.0.0.1` can be reached by any web page open in your browser, not only by you. A web page on another site cannot read your pack, but it can try to send requests to `127.0.0.1`. Two attacks matter here, and three checks block them. The `guard` function in `selector.go` does the first two checks and `parseStart` does the third:

- **DNS rebinding.** A malicious site gives its own domain name an address that first points to the site and then switches to `127.0.0.1`. The browser now thinks that its own site is talking to your local port, and lets the page read the answers. But the request still carries the *attacker's* domain in the `Host` header. `guard` accepts only `127.0.0.1:<port>` and `localhost:<port>` (case-insensitive) and answers 403 to anything else.
- **Cross-site requests**, blocked by two checks:
  - **Origin check.** If an `Origin` header is present, it must be exactly `http://127.0.0.1:<port>` or `http://localhost:<port>`. A request without `Origin` (a plain address-bar visit, `curl`) passes this check; the Host check still applies to it.
  - **Content-Type check on `POST /api/start`.** A web page can send a POST to another address without asking permission first, as long as the content type looks like a plain form or text. A request with `Content-Type: application/json` forces the browser to ask first (a "preflight" request), and this server never grants it. `parseStart` therefore demands `application/json` and answers 400 to anything else. This stops a hostile page from starting a model on your PC.

On top of that, every response carries `Cache-Control: no-store`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY` and a Content-Security-Policy that allows only files from the same address (`default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; connect-src 'self'; ...`). The page script builds its text with `textContent` and `createElement`, never `innerHTML`; a test checks that too.

Not covered by these checks: there is no password. Anyone who can already run programs on your PC, or reach the port with the right `Host` header from the same machine, can use the page. The page and the started `llama-server` are not exposed to the network because they listen on `127.0.0.1`. `llama-server` itself has no login either.

## The wizard page

`wizard.Run` follows the design of the selector page: it listens on `127.0.0.1` only (it refuses a listener on any other address), prints the address, opens the browser and waits for Ctrl+C. Unlike the selector, it also downloads files and writes to the drive you choose, so it adds a random key and checks more of what it is told. It returns when the context is cancelled or the page server fails; on the way out it cancels a running build and gives it up to 30 seconds to remove its temporary files.

Routes (`handler` in `wizard.go`). Every `/api/` route needs the key.

| Route | What it does |
|---|---|
| `GET /`, `GET /app.js`, `GET /style.css` | The page, its script and its style, embedded in the program. No key needed: this is how the browser gets the page. |
| `GET /api/info` | JSON: the system the wizard runs on, which `llm-run` programs it found for each system (`os`, `arch`, `found`) and whether `HF_TOKEN` is set (a yes or no, never the token). |
| `GET /api/drives` | The drives of this computer with their file system, size, free space, whether they are removable or the system drive, whether the page may offer to format them (`canFormat`), and plain-English warnings (FAT32, little space, not a USB stick). |
| `POST /api/folder` | Body `{"path": "..."}`. Checks a folder typed by hand and describes its volume. A folder that does not exist is described, not created. |
| `GET /api/releases` | Lists the recent llama.cpp releases that offer at least one runtime, and the recommended one. The wizard remembers the list for the session. |
| `GET /api/targets?tag=` | The runtimes (Windows, Linux, macOS; CPU, Vulkan, CUDA) of one release from that list, with size and whether every file has a published SHA-256. |
| `POST /api/model/inspect` | Body `{"ref": "..."}`. A Hugging Face link or `user/repo`. Answers the license, whether the repository is gated, and its GGUF files with size and SHA-256. |
| `POST /api/format` | Body `{"path", "filesystem", "label", "confirm", "size", "currentFilesystem", "currentLabel"}`. Windows only. Checks everything again against a fresh list of the drives and erases the removable drive with a new exFAT or NTFS file system. Windows asks for administrator permission. |
| `POST /api/plan` | Body `{"dest", "tag", "targets", "models", "vcruntime", "reuse"}`. Validates everything and answers the steps, the download size, the space needed, warnings and errors. Writes nothing. |
| `POST /api/build` | The same body. Plans again and, when there are no errors, starts the build and answers `{"job": "<id>"}`. |
| `GET /api/job?id=` | The state of a build (`running`, `done`, `failed` or `cancelled`), each step with its progress, the log, and at the end the result or the error. |
| `POST /api/cancel` | Body `{"job": "<id>"}`. Cancels a running build. |

Status codes worth knowing: 400 for a request or plan that is not acceptable (`POST /api/build` answers with the first problem), 403 for a failed Host, Origin or key check, 409 for a build that is refused because another one runs (or a format that is refused because a build or another format runs, and the other way round), 503 for a format refused because the wizard is shutting down, 413 for a body over 64 KiB, 415 for a body that is not `application/json`, 422 when a repository has no GGUF file, 502 when GitHub or Hugging Face cannot be reached or answers with an error.

### The security model of the wizard

- **Loopback only.** The listener must be on a loopback address, or `Run` stops.
- **Host and Origin.** As in the selector, the `Host` header must be `127.0.0.1:<port>` or `localhost:<port>` (the defence against DNS rebinding), and an `Origin` header, when there is one, must be the wizard's own page. Both are checked on every request, the page files included.
- **A random key, traded once.** `Run` makes two 128-bit random values: the session key (Go code can set another one, which the tests do) and a one-time launch key. The address it prints and passes to the browser program is `http://127.0.0.1:<port>/#k=<launch key>`, so the session key is never in the console or in the arguments of `xdg-open`, `open` or `rundll32`, where other users of a shared computer could read it. A browser never sends the part of an address after `#`; the page script reads the launch key, removes it from the address bar and trades it once through `POST /api/session` (header `X-Wizard-Launch`, the one API call without the session key) for the session key, which it keeps in `sessionStorage` and sends in the `X-Wizard-Token` header of every API call. The launch key works once, so the address left behind is useless after the page has loaded; a wrong launch key does not use it up. Comparisons are constant-time. This is what stops another program or user on the same PC, and a page that guessed the port, from using the API; a program that reads the address and reaches the wizard before your browser does would win the race, but the page then says the address was already used.
- **Strict requests.** A `POST` needs `Content-Type: application/json` (so a browser must ask before sending it from another site), a body of at most 64 KiB, no unknown field and nothing after the JSON object.
- **Response headers.** `Cache-Control: no-store`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY` and a Content-Security-Policy with `default-src 'none'` that allows scripts, styles, fonts and connections only from the wizard's own address.
- **The server decides what is downloaded.** The page can only name things the wizard listed in this session: a release tag from `GET /api/releases`, runtime ids from `GET /api/targets` for that release, and a Hugging Face file that `hf.Inspect` found in the repository. The download addresses of runtimes come from the answer of GitHub, never from the page. Hugging Face names go through `hf.ParseRef` and the same validation as `llm-pack add-hf`. Download sizes and hashes are checked as in `llm-pack`.
- **Where it writes.** The destination folder must be an existing, absolute, local folder without `..`, `:` after the drive letter or control characters; it must not be a network path, the root of the system drive or the folder of the wizard program. Everything is written in a new folder named `pack` inside it: temporary files in `pack/data/tmp`, the rest in the layout of any pack. A `pack` folder that is a link, a file, or a non-empty folder that is not a pack is refused, and a pack the session did not create is added to only when the person asks for it. A local model path must be an absolute path to a non-empty regular `.gguf` file that starts with the GGUF signature and is not a link (the build copies what the path names, so a link could copy any readable file). On the pack the launcher is `llm-run.exe` for Windows, `llm-run` for Linux and `llm-run-macos` for macOS, so one pack can hold all three systems. One pack can also hold both processor types of a system: the ARM runtimes go in their own folder (`bin/windows-arm64`, `bin/linux-arm64`, `bin/macos-arm64`), Windows keeps a single x64 `llm-run.exe`, and Linux and macOS get one program per processor plus a selector script (`launchers.go`). Only a legacy layout where the runtime of the other processor type sits in the same folder is refused. pack.json does not record the CUDA version of a runtime, so an existing CUDA runtime is replaced unless this session added exactly that version itself. When a build is resumed, the bytes of a partial download already in `data/tmp` are not counted again in the free-space check.
- **The token.** `hf.TokenFromEnv` is the only source. The options of the Hugging Face calls take the token from the environment whatever the program was configured to do, and every message that reaches the page passes through a function that replaces the token text with `[redacted]`.
- **Formatting.** `POST /api/format` is the one route that erases something. The request carries the drive as the page showed it (size, name, file system) and the typed drive letter; the server lists the drives again and refuses a drive that is not removable, is the system drive, holds the wizard's program or the folder it was started in (also where links lead), or is not the drive that was shown. The elevated command checks again that the volume is removable, has the same size and is not on the Windows disk. The format is not stopped when the page is closed, and PowerShell is started by its full path.
- **Limits.** At most 12 runtimes and 16 models per request, paths and names of at most 4096 characters, a job log of at most 500 lines of 300 characters, a llama.cpp license text of at most 1 MiB that must be plain text, and one running build at a time.

What is left to the person: reading the licenses, trusting the programs they download (GitHub's checksum proves the file is the one GitHub published, not that it is safe), keeping the console window with the key private, and choosing the right drive. See [security-and-antivirus.md](security-and-antivirus.md).

### How a build works

`startJob` turns a valid plan into a list of steps and runs them in a goroutine: create the pack folder; for each runtime, download its archives into `data/tmp`, check their SHA-256 when GitHub published one, and add the runtime (fetching the llama.cpp license from the license host when the archive has none); copy the Visual C++ files; for each model, fetch its license, download it with resume (or copy a local file) and register it; copy the `llm-run` programs; check the finished pack. Progress of a step is reported at most every 250 ms. Cancelling the context stops a download, a copy or an extraction; the step is marked failed with the text "Cancelled", the job ends as `cancelled`, a half-downloaded model stays in `data/tmp` so that the next build resumes it, and everything else the build created there is removed. A finished build removes `data/tmp` (and `data` when it is empty again). The wizard looks for `llm-run` next to itself (for its own system) and in the sibling folder `../<os>-<arch>` for any system, the layout `scripts/build.ps1` creates.

## Safety measures in the code

A summary of the protections, with the numbers from the code.

### Unpacking (`src/internal/runtime/extract.go` and `extract_tar.go`)

A **zip-slip** attack is an archive whose entries have names like `../../x` so that unpacking writes outside the target folder. A **zip bomb** is a small archive that expands into a huge amount of data. `extractZip` first checks every entry, and only if all are fine does it write anything. It refuses:

- names that are empty, absolute (`/x`), contain `..` or `.` elements, empty elements, a backslash, a colon (drive letters and Windows alternate data streams), control characters, or an element ending in a dot or a space;
- Windows device names (`con`, `prn`, `aux`, `nul`, `com1`-`com9`, `lpt1`-`lpt9`, with or without an extension) on every system, because a pack is meant to travel between systems;
- symbolic links and anything that is neither a regular file nor a folder;
- two entries that differ only in upper/lower case (they would collide on Windows);
- an entry whose resolved target is outside the target folder (`within`);
- more than **5000** entries in total across all archives (`MaxEntries`);
- more than **2 GiB** (`MaxUncompressedBytes`) in total across all archives, judged from the sizes in the headers;
- an entry whose real size differs from the size in its header (a lying header cannot sneak more data through, because the copy is limited to the announced size plus one byte).

A `.tar.gz` goes through `extractTarGz`, which applies the same name checks, the same entry and size budgets and the same case-collision rule. The budgets count what is really read from the decompressed stream, not what the headers claim (`guardReader`), and the gzip checksum is verified at the end. It also refuses hard links, device files, pipes and any other entry type. **Symbolic links** are not refused, because versioned libraries are often shipped as links and an exFAT stick cannot store them. They are resolved after the whole archive has been read and written as regular copies of their final target (`materializeLink`). A link is refused when its target is empty, absolute, contains a backslash, a colon or a control character, leaves the extraction folder, names a folder or a missing entry, forms a loop, or needs more than 8 hops (`maxLinkHops`). The copies count against the size budget.

Permissions (`filePerm`): `llama-server` and `llama-server.exe` are always written with mode `0755`, even when the archive carries no permission bits (zips made on Windows never do, and a file that is not executable cannot be started). Any other file keeps an executable bit only if the archive set one (`0755`), otherwise it is `0644`.

### Hash verification

- `AddModel` hashes the model while copying, then reads the copy back and compares size and SHA-256 before the file gets its final name.
- `llm-pack verify` re-hashes every model and compares with `pack.json`; it also checks that license files exist and that each runtime folder contains `llama-server` (or `llama-server.exe`).
- `hf.Download` compares with `--sha256` or `X-Linked-ETag` and deletes the `.part` file on a mismatch.
- `add-runtime --sha256` verifies the archive, and does it on the same open file handle that is later unpacked, so the file cannot be swapped in between. `FetchArchive` hashes the bytes while they download, compares the result before moving the file into place, and leaves nothing at the destination on a mismatch.
- At start-up, `llm-run` checks only that the model file exists, is a regular file and has the recorded size. It does not hash (see `launch` above).
- A runtime has no recorded hash. The Visual C++ DLLs copied by `add-vcruntime` are checked for size and for the `MZ` marker only, not for a signature.

### Atomic writes

An **atomic write** means the final file appears all at once or not at all. The pattern is: write to a temporary file in the same folder, flush it, then rename it. A rename inside one folder is all-or-nothing on the common file systems. It is used for `pack.json` (`manifest.Save`), model copies (`copyVerified`, `.part` files), license files (`copyLicense`, `writeFileAtomic`), Hugging Face downloads (`.part` then rename), runtime archives (`FetchArchive`), the Visual C++ DLLs (`vcruntime.writeAtomic`) and the runtime folder itself (`Add` stages and swaps; its `moveWithRetry` tries up to 4 times, 100 ms apart, because a Windows antivirus may briefly hold a freshly written file).

### Size limits

| What | Limit | Where |
|---|---|---|
| Total unpacked size of a runtime | 2 GiB | `runtime.MaxUncompressedBytes` |
| Entries in the archives of a runtime | 5000 | `runtime.MaxEntries` |
| Runtime archive download (`--url`) | 4 GiB | `runtime.MaxDownloadBytes` |
| Redirects while downloading | 10 (and https to http is refused in `FetchArchive` and in the license download) | `runtime/fetch.go`, `llm-pack/runtimecmd.go`, `hf.maxRedirects` |
| Chain of symbolic links in a `.tar.gz` | 8 hops | `runtime.maxLinkHops` |
| Model license text | 10 MiB | `pack.maxLicenseSize` |
| Runtime license text | 4 MiB | `runtime.maxLicenseBytes` |
| License text from Hugging Face | 1 MiB | `hf.maxLicenseSize` |
| llama.cpp license downloaded by `add-runtime` | 1 MiB | `maxLlamaLicenseBytes` in `llm-pack/runtimecmd.go` |
| Each Visual C++ DLL | 10 KiB to 8 MiB | `vcruntime.minDLLBytes`, `maxDLLBytes` |
| Body of `POST /api/start` | 4 KiB | `selector.maxBody` |
| Body of every `POST` of the wizard | 64 KiB | `wizard.maxBody` |
| Runtimes and models in one wizard request | 12 and 16 | `wizard.maxTargets`, `maxModels` |
| llama.cpp license fetched by the wizard | 1 MiB | `wizard.maxLicenseBytes` |
| Answer of the GitHub release list | 16 MiB | `releases.maxBodyBytes` |
| One Hugging Face metadata answer, and pages of a file listing | 8 MiB, 50 pages | `hf.maxInspectBody`, `maxTreePages` |
| Log lines in a start-up error | 20 lines, from at most the last 64 KiB | `launch.logTailLines`, `logTailMaxBytes` |

### Token handling

A Hugging Face **access token** is a secret string that proves who you are to Hugging Face, needed for some models. The rules:

- The only source is the `HF_TOKEN` environment variable (`hf.TokenFromEnv`). There is deliberately no `--token` option. If you type an unknown flag whose error text mentions "token", `flagError` in `llm-pack/main.go` replaces the message with "tokens are not accepted on the command line", and flag errors never echo the value you typed.
- The token is sent only in an `Authorization: Bearer` header to the host you are downloading from. When a redirect leaves the original scheme or host (Hugging Face redirects large files to a download server), the header is dropped.
- Errors pass through `redactErr`, which replaces the token text with `[redacted]`, so it never shows up in a message or a log.
- URLs shown to you by `add-runtime --url` are cut to scheme, host and path (`redactURL`): no query string, no user name and password, since those can carry tokens.
- The launcher removes `HF_TOKEN` and `HUGGING_FACE_HUB_TOKEN` from the environment of `llama-server`.
- `llm-wizard` follows the same rules: the token comes from `hf.TokenFromEnv` only, the page learns just whether one is set, and errors shown on the page have the token text replaced. The test-only `--hf-base` option accepts only an address on this computer, so it cannot be used to send a token elsewhere.
- Nothing writes a token to a file. `scripts/check-public-ready.ps1` also searches the repo for strings that look like Hugging Face tokens.

### The FAT32 guard

**FAT32** is an old USB-stick file system that cannot store a file of 4 GiB or more. Many models are bigger than that. If you copy one to a FAT32 stick, the copy would fail late and confusingly. `AddModel` checks first: if the file is larger than 4294967295 bytes (`maxFAT32FileSize`) and the drive of the pack is FAT or FAT32 (`isFAT(fsTypeOf(modelsDir))`), it stops with a message telling you to format the stick as exFAT or NTFS. The check works on Windows and Linux; elsewhere the file system type is "unknown" and the copy is attempted.

### Other guards worth knowing

- `checkPortFree` refuses a port that something already listens on, by trying both to bind and to connect, so an old server cannot answer the health check in place of the new one. `waitHealthy` also makes sure its own child is still alive and asks twice (250 ms apart) before declaring success.
- `Start` waits 120 seconds for health by default; the selector waits 5 minutes and `llm-run --model` waits 10 minutes, because a big model on a slow stick can take that long to load.
- `Stop` is idempotent and safe to call from several threads of the program at the same time.

## Testing

Run everything with:

```
go build ./...
go vet ./...
go test ./...
powershell -NoProfile -File scripts/check-public-ready.ps1
```

The last script needs `git` and a git checkout of the repo: without them it fails with exit code 1 ("git listing failed"). A fresh clone has no `local/forbidden-patterns.txt`. In that case the script prints a yellow warning and runs only its built-in checks.

### Unit tests

Unit tests sit beside the code (`*_test.go` in each package), because Go requires that. They cover, among other things: manifest validation and round trips (`manifest_test.go`); the copy, FAT32 and failure cleanup logic of `AddModel` (`pack_test.go`); resume, redirects, token redaction and hash checks of the downloader against a local fake HTTP server (`hf_test.go`); zip-slip, zip-bomb and rollback cases, `.tar.gz` extraction with its link and budget rules, and the executable bit (`extract_test.go`, `extract_tar_test.go`, `add_test.go`, `fetch_test.go`, `perm_test.go`); the Visual C++ DLL copy and its undo steps (`vcruntime_test.go`); the `llm-pack` commands, including the automatic license download against a local server (`main_test.go`, `addhf_test.go`, `runtimecmd_test.go`, `vcruntimecmd_test.go`); parsing of `nvidia-smi` output, detection with fake probes and the `Choose` and `Fallbacks` rules (`hw_test.go`); isolated environment, argument building, port checks, health waiting, stopping (`launch_test.go`); and the selector routes, header checks and rejection of bad requests (`selector_test.go`). The new packages have their own: drive listing and folder description with fake probes (`drives_test.go`); release lists, runtime targets and the recommendation against a fixture of a GitHub answer (`releases_test.go`, `targets_test.go`, `testdata/`); `hf.Inspect` and `hf.ParseRef` against a fake server (`hf_inspect_test.go`); and the wizard's routes, guard, plan rules and build job against a fake GitHub, license host and Hugging Face on loopback (`wizard_test.go`, `plan_test.go`, `job_test.go`, `embed_test.go`). The command-line programs have tests too (`src/cmd/*/main_test.go`).

To test the launcher without a real model server, the test binary of the `launch` package can act as a fake `llama-server`: `TestMain` in `src/internal/launch/main_test.go` turns the process into a tiny HTTP server when `PLLM_FAKE_SERVER=1` is set, with knobs to delay `/health` or to crash at once. The tests copy the test binary into a synthetic pack as `llama-server`.

### Documentation tests

`tests/docs/docs_test.go` runs under `go test ./...` too, so editing a doc can make a test fail. It checks that:

- the required doc files exist (`TestRequiredFilesExist`);
- the README has its key headings (`TestReadmeHasKeySections`);
- everything is English only, with no accented characters (`TestEverythingIsEnglish`);
- every relative link between files points to a file that exists (`TestRelativeLinksResolve`);
- the docs contain no e-mail addresses and no user-profile paths (`TestNoPersonalDataInDocs`).

### The end-to-end test

`tests/e2e/e2e_test.go` (`TestEndToEnd`) uses the real programs, and a stand-in for the part that needs a real model. It needs the Go toolchain, because it builds with `go build`. It does this:

1. Builds `llm-pack`, `llm-run` and `tests/e2e/fakeserver` into a temporary folder.
2. Creates a tiny fake model (the bytes `GGUF` plus 64 KiB of filler), a fake license, and a synthetic "llama.cpp release" zip containing the fake server renamed to `llama-server` (with `.exe` on Windows) plus a license file. It is a zip built in a temporary folder; no archive is stored in the repo.
3. Runs the real `llm-pack`: `init`, `add-model`, `add-runtime` (with `--backend cpu`), `verify` and `list`.
4. Copies `llm-run` into the pack folder, as it would sit on a stick, and starts it with `--no-browser`.
5. Reads the selector address from its output, calls `GET /api/options` and checks the model and the single `cpu` backend.
6. Calls `POST /api/start` for the fake model on a free port, then calls the started server's `/v1/models`.
7. Calls the fake server's `/args` endpoint and checks that the command line contains `--jinja` and `-m`, `--alias fake-model` (the model is served under its pack id), `-c 8192` and `-np 1` (the defaults), contains no `--n-gpu-layers` (CPU run), and that `TEMP` and `HOME` seen by the child point inside the pack's `data/` folder. The path comparison resolves both sides first (`isInside`), because Windows can spell the same folder in a short form such as `RUNNER~1` and in a long one. Checks that `data/logs/llama-server.log` exists.
8. On Windows and Linux, kills `llm-run` and checks that the fake server stops answering within 10 seconds.

The fake server (`tests/e2e/fakeserver/main.go`) reads only `--host` and `--port` and ignores the rest of the arguments (it only reports them), answers `/health`, `/v1/models` and `/args`, and exits by itself after 90 seconds if forgotten. It writes its process id to the file named in `FAKESERVER_PIDFILE` so that the test can kill it if the launcher itself had to be killed.

### The wizard end-to-end test

`tests/wizard/wizard_test.go` runs the real `llm-wizard`. `TestMain` builds `llm-wizard`, `llm-run` and `llm-pack` once into a temporary folder named like a `dist/<os>-<arch>` folder, and puts a stand-in `llm-run` for Linux in the sibling folder `linux-amd64` (unless the test runs on Linux amd64), so the wizard finds launchers the way it does in `dist/`. One local HTTP server plays GitHub (a release with a synthetic Windows `.zip` that has no license file and a synthetic Linux `.tar.gz` that has one, both with correct published digests), the host of the raw llama.cpp license, and Hugging Face (a small fake repository whose model is served with `Range` support). Each test starts `llm-wizard --no-browser --port 0` with `--github-api`, `--hf-base` and `--raw-base` pointing at that server, reads the address from its output, and uses the API with the key the way the page does (key header, `Origin`, JSON bodies). The tests cannot import the internal `manifest` package, so they read `pack.json` with their own types and let `llm-pack verify` do the real validation. The process is always killed by its PID in `t.Cleanup`, and the test removes `HF_TOKEN` from its environment.

- `TestWizardBuildsAPack` goes through `info`, `folder`, `releases`, `targets`, `model/inspect`, `plan` and `build`, polls the job until it is done, and checks the pack: valid `pack.json`, the model (id, size, SHA-256, source, license file) and both runtimes registered with their programs and licenses, the license fetched once from the license host, the launchers copied, no `data/tmp` or `.part` file left, nothing in the destination folder except `pack`, `llm-pack verify`, and `llm-run --list` (through `--pack` and through the copy inside the pack).
- `TestWizardRejectsWrongKeyHostAndOrigin` checks that a missing or wrong key, a wrong `Host` and a foreign `Origin` all get 403 and write nothing.
- `TestWizardOneBuildAtATimeCancelAndResume` stalls the model download, checks that a second build is refused with 409, cancels the first, checks that the pack holds the runtimes but no model and only the resumable partial download, and builds again to see the download resume with a `Range` request.

Not tested there: Ctrl+C sent to the wizard process (the unit test of `src/cmd/llm-wizard` cancels the context the way Ctrl+C does), a real browser, and the real services.

### The public-readiness script

`scripts/check-public-ready.ps1` lists what a commit could publish (files tracked by git plus new files that are not ignored) and fails with exit code 1 if it finds any of:

- a forbidden kind of file: `.exe`, `.dll`, `.pdb`, `.gguf`, or anything under `local/`;
- a file larger than 5 MB;
- text that looks like a user-profile path, a `/home/<name>/` path other than the neutral sample names, an e-mail address, a private key, a Hugging Face token or an assignment such as `password = ...`;
- any private word listed in `local/forbidden-patterns.txt` (a git-ignored file, so the script never contains the words it forbids).

It prints `READY` and exits 0 otherwise. It only reads the repo; it does not run in the build.

### What is not covered

Be aware of these gaps. None of the tests do any of the following:

- **A real `llama-server` with a real model, in the automated tests.** Everything above the process boundary is tested with a fake. A real run was done once by hand on 2026-11-29, on one Windows PC with the CPU backend, with llama.cpp release b12842 and three real models (Qwen3-0.6B, Nemotron 3 Nano 4B and Nemotron Nano 9B v2, all Q4_K_M): the real program accepted the arguments the launcher builds, started in about 5 seconds with a warm disk cache and answered through the API. Where the real program writes its files, other PCs and other llama.cpp releases are not verified.
- **A clean physical Windows PC.** Whether the Windows programs need the Visual C++ DLLs on a PC that lacks them, and whether `add-vcruntime` fixes it, was tried once in a clean Windows 11 virtual machine (they did, and it did), not on a physical PC.
- **CUDA, and Vulkan beyond one machine.** The rules in `hw.Choose` are tested with fake detection results only. Vulkan was run once on a real NVIDIA laptop GPU (see the README status table); CUDA and Vulkan were measured on 2026-12-23 on one NVIDIA RTX laptop GPU and on Intel integrated graphics (see the README); AMD was tried by the owner, who has not recorded the card or the results.
- **A real USB stick.** Nothing is run from removable media, and the FAT32 guard is tested with a lowered size limit and a fake file system type, not a real FAT32 drive.
- **Linux and macOS.** The programs compile for them (`scripts/build.ps1` builds them and marks them "compile-only"), and the CI workflow runs the automated tests on Ubuntu and macOS as jobs that may fail without blocking. One real model has run on Linux (in a virtual machine). On macOS, one real model answered on a GitHub Actions runner (macOS 26.7.2, arm64), from a pack on an exFAT disk image, with the launcher still called `llm-run` (on the pack it is now `llm-run-macos`); nothing was tried on a real Mac, a real stick, with a double click, with Gatekeeper dialogs or on other macOS versions. Pulling the stick was tested only on Linux with a simulated stick, in the page mode (idle and while loading) and in the terminal mode (idle); the terminal mode while loading and macOS were not tried. On Windows it was tested the same way, with a simulated removal in a virtual machine (forced dismount): `llama-server.exe` was always gone within 0.2 to 11 seconds, with the message and exit code 1 in most tests, and with Windows ending `llm-run.exe` first (exit code 0xC0000006) and no message in the others. The `.tar.gz` path is tested with archives built by the tests, not with an official download.
- **How antivirus software reacts** to the built programs or to a pack.
- **The page in a real browser.** The scripts of the selector and of the wizard, and the chat page, are not driven by a browser. Tests check what the servers send and what they refuse.
- **The wizard with a person and a real stick.** Its automated tests use fake GitHub, license and Hugging Face servers. It was run once against the real GitHub and Hugging Face (2026-11-30, driven by a script, not by a person in a browser); a real USB stick has not been tried.
- **Foreign packs.** `verify` does not check that `llama-server` is the genuine program.

## Where to extend it

### Make Linux and macOS packs work for real

Most of the code is already system-aware: the manifest accepts `linux` and `macos`, `llm-pack add-runtime` takes `--os` and `--arch` and reads both `.zip` and `.tar.gz` files (the format of the llama.cpp releases for those systems), `hw.Detect` knows the Linux and macOS ways of reading RAM, the launcher looks for `llama-server` without `.exe`, and `Stop` uses SIGTERM there. What is missing is real testing, plus these known limits:

- Nobody has run a Linux or macOS pack from a real stick or on a real Mac. Do that first, with a real model. (A macOS CI runner and a Linux VM did run one; see "What is not covered".)
- Exec permission: `llama-server` is always written with mode `0755`, but exFAT, the format recommended for sticks, has no execute permission bit, so starting the programs straight from an exFAT stick on Linux or macOS may not work. Not verified.
- On macOS (`proc_unix.go`) nothing ties the server to `llm-run`, so a killed `llm-run` can leave `llama-server` running (seen on a macOS runner with `kill -9`). macOS has no equivalent of the Linux parent-death signal.
- The FAT32 guard does nothing on macOS (`fsinfo_other.go`). Give `detectFSType` a real implementation if you want it.
- macOS has no entry for Apple's graphics interface in the backend list, and `hasVulkan` always says no on macOS. A macOS runtime would be registered as `cpu`; whether that build uses the GPU is up to the build.

Then add the test that matters: run the e2e test on that system, and try a real model.

### Add a new backend

A backend name appears in several places, which must stay in step. Search for `"vulkan"` and you will find them:

- `validBackends` in `src/internal/manifest/manifest.go`, in `src/internal/runtime/add.go` and in `src/cmd/llm-pack/commands.go` (and the usage text in `src/cmd/llm-pack/main.go`);
- `backendOrder` in `src/internal/hw/choose.go`, where the position sets the preference;
- the `switch` in `hw.Choose`, which decides when to pick it and how much to offload;
- `hw.Detect` and `Probes`, if the backend needs a new way of detecting that it will work;
- the text of `--help` in `llm-run`, and the tests for each of the above.

### Add a new model source

`add-hf` is the pattern to copy (`cmdAddHF` in `commands.go`): fetch the file and its license into a work folder inside the pack, then hand the local file to `pack.AddModel` (with `Move` and the SHA-256 you already computed, so the file is renamed into `models/` instead of copied), which does the verification and registration. Pass the origin in `AddModelOptions.Origin`, so the entry is written once. A new source therefore needs its own small package like `hf` (download, resume, hash check, token rules) and its own command. Keep the rule that secrets come from the environment only, and that the license is fetched or the user is warned.

### Partial GPU offload

Automatically, a model either goes fully to the GPU or entirely off it (by hand, `llm-run --gpu-layers` sets any number). The plumbing is mostly there: `Choice.GPULayers` is a number, and `buildArgs` already passes `--n-gpu-layers <n>` for any non-zero value. Two things are missing:

- **A layer count.** To say "put 20 layers on the GPU" you must know how many layers the model has and how big each one is. That information is inside the GGUF file, and the repo has no GGUF reader (`pack.AddModel` does not look inside the file). You would add a small reader, or estimate from file size.
- **A rule in `hw.Choose`** that returns a number between 0 and all when the model does not fit but part of it does, leaving headroom as the current 20% rule does.

Both `selector.validate` and `llm-run`'s `direct` take the layer count from `hw.Choose`, so one change there reaches both. Update the tests in `hw_test.go` and the reason texts. Try it on real hardware: a wrong count can make the server fail to start or run slower than on the CPU alone.
