# portable-llm

<p align="center">
  <img src="docs/images/hero.svg" alt="portable-llm: a USB stick labelled pack, an arrow to a laptop showing a chat, and the text: A language model on a USB stick. Plug in, run, chat. No installer, no cloud, no Ollama needed." width="100%">
</p>

<p align="center"><strong>Put a language model and everything it needs into one folder, carry it on a USB stick, and chat with it on a Windows PC, normally without installing anything.</strong></p>

<div align="center">

[![CI](https://github.com/pamayaza/portable-llm/actions/workflows/ci.yml/badge.svg)](https://github.com/pamayaza/portable-llm/actions/workflows/ci.yml)
[![License: PolyForm Noncommercial](https://img.shields.io/badge/license-PolyForm%20Noncommercial-blue.svg)](LICENSE)
![Tested on Windows](https://img.shields.io/badge/tested%20on-Windows-0078D6.svg)
![Status: early development](https://img.shields.io/badge/status-early%20development-orange.svg)

</div>

<p align="center">
  <a href="#download-and-run">Download and run</a> |
  <a href="#quick-start">Quick start</a> |
  <a href="#faq">FAQ</a> |
  <a href="docs/usage.md">Usage guide</a> |
  <a href="docs/architecture.md">Architecture</a> |
  <a href="docs/models-and-licenses.md">Models and licenses</a> |
  <a href="docs/security-and-antivirus.md">Security</a>
</p>

No Ollama, no LM Studio, and no installer to run on the PC you plug the stick into. The project is in early development: read [Status and limitations](#status-and-limitations) before you rely on it. Ready-made programs for Windows and Linux are on the [Releases page](https://github.com/pamayaza/portable-llm/releases) (see [Download and run](#download-and-run); they are not signed). You can also build them from the source, which needs Go (see [Quick start](#quick-start)).

**License:** free for personal use, study, research, hobby projects and noncommercial organizations. Companies and any commercial use need a commercial license: see [License](#license).

## At a glance

| Topic | In short |
|---|---|
| **What you carry** | One ordinary folder (a "pack"): a GGUF model file, the official llama.cpp runtime, the license texts, a `pack.json` list and the `llm-run` launcher. |
| **What the PC needs** | Windows 64-bit (the system tested most; Linux, macOS and Windows on ARM were tried only in the limited ways listed in [Status and limitations](#status-and-limitations)), enough memory for the model, and a web browser. A clean PC may also need the Visual C++ runtime DLLs, which `llm-pack add-vcruntime` can put in the pack (tried once in a virtual machine, not on a physical PC). exFAT or NTFS is recommended for the stick: FAT32 cannot hold a file of 4 GiB or more. |
| **What it never does** | Install anything on the PC, download anything while running a pack, or listen on anything but `127.0.0.1` (only your own PC can reach it). |
| **Where the engine writes** | `llm-run` points the engine's temp, home, config and cache locations at the pack's `data/` folder. What the real llama-server writes elsewhere has not been checked. |

**Video:** [how to use the stick](docs/videos.md), in five languages (AI-generated voice).

## What is portable-llm?

portable-llm is three small programs written in Go.

- **`llm-pack`** builds a "pack": a folder that holds a model file plus the official llama.cpp program (the engine that actually runs the model).
- **`llm-run`** starts a pack: it picks the right engine for the PC it is plugged into, starts it, and opens a chat page in your web browser.
- **`llm-wizard`** builds a pack for you without typing commands: it opens a page in your browser where you choose the drive, the runtimes and the models, then press Build.

Everything stays on your computer: the chat server only listens on your own machine.

<p align="center">
  <img src="docs/images/how-it-works.svg" alt="How portable-llm works in three steps: Pack (llm-pack builds a folder with the model, llama.cpp and licenses), Carry (copy the folder to a USB stick, exFAT or NTFS recommended), Run (llm-run starts it on a Windows PC, with a chat page and an OpenAI-style API). A caption says llm-run points the engine's temp and cache folders at data/ inside the pack and that the browser keeps its own traces." width="100%">
</p>

What you get:

- One folder you can copy, carry and unplug. No installer, nothing to uninstall.
- While it runs, `llm-run` points the engine's temporary files, caches and logs at the pack folder instead of the host PC (what the real llama-server writes elsewhere has not been checked).
- A chat page in your browser, served by the model on your own PC.
- An API (a way for other programs to talk to the model) that follows the OpenAI format, so many existing tools can use it.
- A check (`llm-pack verify`) that tells you if a copy of the pack is damaged.
- The llama.cpp license text, and the license text of each model when one is given or found, stored inside the pack.

<p align="center">
  <img src="docs/images/stick-and-pc.svg" alt="What lives where: the USB stick holds the pack (the model, the llama.cpp runtime, the license texts and a data folder); llm-run serves it on 127.0.0.1 only; the PC it is plugged into needs nothing installed, only Windows 64-bit, enough memory and a browser, and maybe the Visual C++ DLLs. The browser keeps its own chat history, and what llama-server itself writes outside data/ has not been checked." width="100%">
</p>

What happens when you run a pack:

```mermaid
flowchart LR
    Stick["USB stick with the pack"] --> Run["llm-run"]
    Run --> Selector["Selector page in your browser"]
    Selector --> Server["llama-server from the pack"]
    Run -->|"direct mode"| Server
    Server --> Chat["Chat page and API on 127.0.0.1"]
```

<details>
<summary>Three terms you will meet</summary>

- A **GGUF** file is a single file that holds a language model in a format llama.cpp can read.
- **llama.cpp** is the open-source engine that runs such a file.
- **llama-server** is the program inside llama.cpp that serves a chat page and an API.

</details>

> [!WARNING]
> Models have their own licenses, and some limit sharing. portable-llm does not change them. Read the license of every model before you hand a pack to someone. See [Models and licenses](docs/models-and-licenses.md).

## Who is it for?

- You are curious about running a language model on your own machine, and you do not want to learn a pile of tools first.
- You want to try a model on a PC where you cannot or do not want to install software, for example a work PC, a friend's PC or a lab machine.
- You want to hand someone a model that works offline, with its license texts included.
- You are a developer who wants a local, OpenAI-style API from a folder, with no installation step.

It is probably not for you if you need a polished desktop app, many tuning options, or a model that is far bigger than the memory of your PC. See [Status and limitations](#status-and-limitations).

## Download and run

You do not need Go or any other tool to build the programs. Each release on the [Releases page](https://github.com/pamayaza/portable-llm/releases) has one archive per system and a `SHA256SUMS` file:

| Your PC | Download | Programs inside |
|---|---|---|
| Windows 64-bit | `portable-llm-<version>-windows-amd64.zip` | `llm-wizard.exe`, `llm-pack.exe`, `llm-run.exe` |
| Linux x64 | `portable-llm-<version>-linux-amd64.tar.gz` | `llm-wizard`, `llm-pack`, `llm-run` |
| Windows on ARM, Linux on ARM, macOS (Intel and Apple chip) | `portable-llm-<version>-other-systems.tar.gz` | the same three programs in `windows-arm64`, `linux-arm64`, `darwin-amd64` and `darwin-arm64` (macOS). **Built but not tested on real hardware.** |

A Windows on ARM PC can also run the x64 programs (under emulation, not yet tried on a real ARM PC).

1. **Check the download.** The hash of the file must match the line in `SHA256SUMS`: `Get-FileHash <file>` in PowerShell, or `sha256sum -c SHA256SUMS --ignore-missing` on Linux.
2. **Extract it.** On Windows, right-click the zip and choose Extract All. On Linux: `tar -xzf portable-llm-<version>-linux-amd64.tar.gz`. All the archives extract into a folder called `portable-llm-<version>` with one subfolder per system (`windows-amd64`, `linux-amd64`, and so on). If you extract the archives into the same place, the wizard can put the launchers for all those systems on the stick.
3. **Open the wizard.** Double-click `windows-amd64\llm-wizard.exe`, or run `linux-amd64/llm-wizard`. A page opens in your browser: choose your USB stick, the llama.cpp runtime and the model, then press Build. It needs an internet connection and writes only inside the folder you choose. The one exception is the optional, Windows-only "Format a drive..." button, which erases a removable drive only after you type its letter.
4. **Run the pack.** Open the stick and start `llm-run.exe` (or `llm-run` on Linux). The chat opens in your browser.

> [!IMPORTANT]
> The programs are **not signed**. Windows SmartScreen may say "Windows protected your PC" (choose More info, then Run anyway), and antivirus software may warn about them; on some work PCs a policy blocks unsigned programs that run from a USB stick. See [Security and antivirus](docs/security-and-antivirus.md). If you do not trust a download, build the programs yourself from the source (see [Quick start](#quick-start)).

A clean Windows PC may not have the Visual C++ runtime; then `llm-run` stops with a message that a Windows system library is missing. Tick "Visual C++ runtime for Windows PCs" in the wizard (it copies the files from the PC that builds the stick, so build it on a PC that has them), or run `llm-pack add-vcruntime` later. Format the stick as exFAT or NTFS: FAT32 cannot hold a model of 4 GiB or more. The page opens in your normal browser and the chat list stays on that PC. To keep the chats on the stick instead, start `llm-run` with `--stick-browser` (read the warning under "Where do my chats go?" first).

What was tried with these programs: Windows (a clean virtual machine and one real PC with a real stick) and Linux (an Ubuntu 24.04 desktop virtual machine with a simulated exFAT stick). The macOS and ARM programs come only as untested builds, in the third archive. See [Status and limitations](#status-and-limitations) for the details.

Prefer to type the commands yourself? The [Quick start](#quick-start) below does the same step by step.

## Quick start

> [!NOTE]
> Windows 64-bit is the system tested most. The steps below build a tiny test pack on Windows. Linux and macOS packs can be built too; what was tried there is listed in [Status and limitations](#status-and-limitations).

Plan for about 1 GB of free space, plus a few minutes of download time. The examples use `E:\pack` as the pack folder. Pick any folder you like: if it is on your USB stick, the pack is already on the stick. The outputs shown below were verified on 2026-11-29 on Windows; only the pack path was shortened to `E:\pack`.

### Easier: the wizard

<p align="center">
  <img src="docs/images/wizard-steps.svg" alt="The four steps of llm-wizard: Where (pick the drive, system drives are flagged, formatting is optional and asks you first), Runtimes (choose a llama.cpp release and the systems), Models (paste a Hugging Face link or pick a .gguf file) and Build (review, build, watch the progress, get a checked pack). A schematic drawing, not a screenshot." width="100%">
</p>

If you would rather click than type, `llm-wizard` does the steps below for you. Get the programs first (a release, or step 1 below), then double-click `llm-wizard.exe` in `windows-amd64\` (`dist\windows-amd64\` if you built them), or start it from a terminal. Keep it in that folder layout: it looks for the `llm-run` launchers next to itself and in the sibling `<os>-<arch>` folders. A page opens in your browser and takes you through four steps: where the pack goes (your USB stick), which llama.cpp runtimes to add, which models to add (from Hugging Face or from a file on your PC), and Build. It downloads and checks everything, copies the `llm-run` launcher into the pack and tells you which licenses to read. It needs an internet connection to build, and it writes only inside the folder you choose. Only when you ask for it, on Windows, it can also format a removable drive as exFAT or NTFS (it erases the drive, Windows asks for administrator permission, and the wizard never offers the drive that holds Windows or a fixed disk). The wizard is new and has been tested against fake servers and, once, against the real GitHub and Hugging Face (driven by a script, not by a person in a browser): see [The wizard](docs/usage.md#the-wizard-llm-wizard) in the usage guide for what it does and its limits. If you prefer to see every command, or the wizard does not work for you, follow the steps below.

### 1. Build the programs

If you downloaded a release (see [Download and run](#download-and-run)), skip this step: your programs are already in the `windows-amd64` folder of the extracted archive, so open a terminal there and go on with step 2. Otherwise, you need Go (the programming language), but only to build the programs once. Install Go 1.27.4 or newer from <https://go.dev/dl/> and check it with `go version`. Download or clone this repository, open a terminal in its folder and run:

```
powershell -NoProfile -File scripts\build.ps1
```

Then move into the folder with the Windows programs, so the next commands are short:

```
cd dist\windows-amd64
```

<details>
<summary>What you should see</summary>

One line per system, ending with a line that starts with `OK - 18 binaries and SHA256SUMS written to dist/`. The Windows programs are in `dist\windows-amd64\`.

</details>

<details>
<summary>PowerShell blocks the script, or you prefer plain Go commands</summary>

If PowerShell says that running scripts is disabled on this system, either run `powershell -NoProfile -ExecutionPolicy Bypass -File scripts\build.ps1` instead, or skip the script and use these commands, which build the same programs for your own system (the last one is only needed for the wizard):

```
go build -o dist\windows-amd64\llm-pack.exe .\src\cmd\llm-pack
go build -o dist\windows-amd64\llm-run.exe .\src\cmd\llm-run
go build -o dist\windows-amd64\llm-wizard.exe .\src\cmd\llm-wizard
```

</details>

### 2. Make an empty pack

```
.\llm-pack.exe init E:\pack
```

<details>
<summary>What you should see</summary>

```
pack ready in E:\pack (models/, licenses/, bin/, skills/, mods/, pack.json)
```

</details>

### 3. Add the llama.cpp runtime

The runtime is the set of files that runs the model. llama.cpp publishes ready-made zip files for Windows (and `.tar.gz` files for Linux and macOS). Let `llm-pack` download the official CPU build for Windows x64 (it works on every PC, so it is the right first try):

```
.\llm-pack.exe add-runtime E:\pack --url https://github.com/ggml-org/llama.cpp/releases/download/b12842/llama-b12842-bin-win-cpu-x64.zip --backend cpu --version b12842
```

<details>
<summary>What you should see</summary>

The official Windows zip has no license file inside, so `llm-pack` downloads the LICENSE of the same release for you and says so:

```
the archive has no license file: using the LICENSE of llama.cpp release b12842, downloaded from https://raw.githubusercontent.com/ggml-org/llama.cpp/b12842/LICENSE
added runtime windows/amd64/cpu in bin/windows/cpu (version b12842)
```

</details>

<details>
<summary>Other ways to add the runtime: a file you downloaded, CUDA, other releases</summary>

Open <https://github.com/ggml-org/llama.cpp/releases>, pick a release and read its list of files ("Assets"): the exact names change from release to release. `--version` is only a label stored in `pack.json`; you can leave it out. Replace the address and the version above with what you see on the release page.

If you downloaded the file yourself to `D:\downloads`, give `llm-pack` the path with `--archive` (`--zip` is the same flag under its old name). `llm-pack` cannot fetch the license in that case, so give it one with `--license`: copy the `LICENSE` file from <https://github.com/ggml-org/llama.cpp> into a text file first.

```
.\llm-pack.exe add-runtime E:\pack --archive D:\downloads\llama-bXXXX-bin-win-cpu-x64.zip --license D:\downloads\llama.cpp-LICENSE.txt --backend cpu --version bXXXX
```

A **Vulkan** build works with many graphics cards. A **CUDA** build is for NVIDIA cards and needs a second zip, the matching CUDA DLL zip from the same release page, which you pass with `--extra-archive` (`--extra-zip` is the old name):

```
.\llm-pack.exe add-runtime E:\pack --archive D:\downloads\<cuda llama zip>.zip --extra-archive D:\downloads\<matching cuda dll zip>.zip --license D:\downloads\llama.cpp-LICENSE.txt --backend cuda
```

`llm-pack` reads `.zip` and `.tar.gz` files and detects the format from the content of the file, whatever its name. The archive must contain `llama-server.exe` (`llama-server` for Linux and macOS). See the backend question in the [FAQ](#faq) for which one to pick.

</details>

<details>
<summary>Only on a PC without the Visual C++ runtime: add-vcruntime</summary>

The llama.cpp programs for Windows need Microsoft files: for x64, three (`vcruntime140.dll`, `vcruntime140_1.dll` and `msvcp140.dll`); for arm64, only `vcruntime140.dll` and `msvcp140.dll`. Many PCs already have them, but a clean Windows PC may not (it was seen once in a clean virtual machine, not on a physical PC). This command copies them from your own PC (its Windows `System32` folder) next to `llama-server.exe` in the pack:

```
.\llm-pack.exe add-vcruntime E:\pack
```

It prints the folder it used, the files it copied and a reminder that these files belong to Microsoft and keep Microsoft's own license terms: check that Microsoft's terms let you share them before you hand the pack to anyone. The command has `--backend` (default `cpu`, use it when you added another backend), `--arch` and `--from <folder>` (copy the files from another folder instead of `System32`).

Running `add-runtime` again for the same backend replaces the whole runtime folder and deletes these DLLs, so run `add-vcruntime` again after every `add-runtime`. It was tried once in a clean Windows 11 virtual machine (without the files `llama-server` did not start; with `add-vcruntime` it did), but not on a physical PC. Details are in the [usage guide](docs/usage.md).

</details>

### 4. Add a model

This downloads a small test model from Hugging Face (a website that hosts models) straight into the pack: the file `Qwen3-0.6B-Q4_K_M.gguf` from the repository `unsloth/Qwen3-0.6B-GGUF`. It is about 0.4 GB.

```
.\llm-pack.exe add-hf E:\pack --repo unsloth/Qwen3-0.6B-GGUF --file Qwen3-0.6B-Q4_K_M.gguf
```

<details>
<summary>What you should see</summary>

Progress lines while it downloads. The finished file is then moved into the pack (there is no second copy and no extra disk use). At the end:

```
added model "qwen3-0.6b-q4_k_m": models/Qwen3-0.6B-Q4_K_M.gguf, 378.3 MiB, sha256 ac2d97712095
```

Because this repository has no license file at its top level (the normal case on Hugging Face), you also get a warning line like this one:

```
warning: unsloth/Qwen3-0.6B-GGUF has no LICENSE, LICENSE.md or LICENSE.txt at its root, so model "qwen3-0.6b-q4_k_m" was added WITHOUT a license file: read the model card and add the license by hand before distributing the pack
```

</details>

<details>
<summary>Model ids, your own .gguf file, and licenses</summary>

The model id (here `qwen3-0.6b-q4_k_m`) is made from the file name. Add `--id` to choose another one. Read the model's license on its Hugging Face page before you share the pack (see [Models and licenses](docs/models-and-licenses.md)). If you already have a `.gguf` file on disk, use this instead:

```
.\llm-pack.exe add-model E:\pack --file D:\models\my-model.gguf
```

</details>

### 5. Check the pack

This re-reads every model file and compares it with the hash (a fingerprint of a file) saved in `pack.json`:

```
.\llm-pack.exe verify E:\pack
```

<details>
<summary>What you should see</summary>

```
OK: 1 model(s) and 1 runtime(s) verified in E:\pack
```

`.\llm-pack.exe list E:\pack` shows what the pack contains.

</details>

### 6. Put the launcher in the pack

`llm-run` finds the pack by looking in its own folder, so copy it next to `pack.json`:

```
copy .\llm-run.exe E:\pack\
```

### 7. Run it

```
E:\pack\llm-run.exe
```

`llm-run` prints a line like `Selector page: http://127.0.0.1:51234/ (press Ctrl+C or use Stop on the page to quit)` and opens that page in your browser. The page lets you choose the model, the backend and the port (leave the port empty to use any free one) and shows what it found about your PC. Press Start. Loading the model can take from a few seconds to a few minutes. When it is ready, the browser moves to the chat page. Keep the `llm-run` window open while you chat. Press Ctrl+C in that window to stop.

To skip the page, name the model and the backend (direct mode):

```
E:\pack\llm-run.exe --model qwen3-0.6b-q4_k_m --backend cpu --port 8089
```

<details>
<summary>What you should see</summary>

```
Starting qwen3-0.6b-q4_k_m with cpu. Loading the model can take a few minutes...
Ready: http://127.0.0.1:8089/
Press Ctrl+C to stop.
```

</details>

> [!IMPORTANT]
> The model server has no password and listens only on `127.0.0.1`. Only programs on the same PC can reach it, but any of them can use it while it runs. Keep it that way: do not forward the port or publish it through a tunnel.

<details>
<summary>All llm-run options</summary>

| Option | Meaning |
|---|---|
| `--pack <folder>` | Use a pack somewhere else (default: the folder that holds `llm-run`). |
| `--list` | Show models and backends and exit. |
| `--model <id>` | Start this model directly, without the selector page. |
| `--backend <name>` | Backend to use: `cuda`, `vulkan` or `cpu`. |
| `--port <n>` | Port between 1024 and 65535, only together with `--model` or `--backend`. |
| `--ctx <n>` | Context size in tokens (default 8192, smallest accepted 256). |
| `--threads <n>` | CPU threads for generation, from 1 to 1024 (default: the model server chooses). Needs `--model` or `--backend`; the selector page has the same setting under Advanced. If a model answers very slowly on the CPU, try the number of physical cores (seen on 2026-12-16: 0.5 tokens/s with the automatic choice on a 24-thread virtual machine, normal speed with `--threads 8`; and on 2026-12-23 on a 24-thread Intel Core Ultra 9: 38 tokens/s with the automatic choice and 94 with `--threads 16`, with a 0.6B model). |
| `--gpu-layers <n>` | Model layers to place on the graphics card, from 0 to 1000 (0 means none; default: chosen from the hardware). Needs `--model` or `--backend`. |
| `--no-browser` | Do not open a browser; print the address instead. |
| `--system-browser` | Open your default browser. This is the default; the chat list stays on that PC. |
| `--stick-browser` | Keep the chat list on the stick: open Chrome, Brave or Chromium (never Edge) with its own profile in `data/browser`. The chats are stored there unencrypted. Do not sign in to any account in that window; delete `data/browser` if you did. |
| `--skills` | Let the model read files with llama-server's read-only tools (`read_file`, `file_glob_search`, `grep_search`). Off by default. They read files on the PC with your permissions, not only the pack's. Experimental. The selector page has the same switch as a "Files" box. |

`llm-run --help` lists them too.

</details>

<details>
<summary>Defaults, memory and what happens when llm-run ends</summary>

By default `llm-run` gives the model a context of 8192 tokens (a token is a small piece of a word; the context is the amount of text the model can keep in view at once, and speed is measured in tokens per second) and a single slot (one chat at a time). This keeps memory use small. In one measurement with the 0.4 GB test model, llama-server's own defaults used 5.1 GB of RAM, and these defaults used 1.6 GB. A bigger `--ctx` lets the model see more text but needs more memory. The model is served under its pack id (for example `qwen3-0.6b-q4_k_m`), so the API's `/v1/models` answer shows that id and no file path.

On Windows and Linux, `llm-run` binds the model server to itself, so the server ends when `llm-run` ends, even if `llm-run` is killed (the end-to-end test checks this with a fake server). The idea is that you can remove the stick without a leftover `llama-server` holding it; this was observed only on Linux with a simulated stick (see below), and not on Windows. macOS does not have this protection yet (on a macOS runner, `kill -9` of `llm-run` left `llama-server` running).

While it runs, `llm-run` also checks the pack about every 2 seconds, in the page mode and in the terminal mode: it reads a few bytes of `pack.json`. After two failed reads in a row (a read that returns an error) it prints "The USB stick or pack folder is no longer readable...", stops `llama-server` and exits with code 1. A read that does not answer at all is taken as the stick being gone only after about 15 seconds without any answer, so a slow, busy stick does not stop a healthy model. The selector page notices when `llm-run` is gone (it checks about every 2 seconds too, and also when you close the terminal window): it says "llm-run is no longer running..." and disables Start, Stop and Open chat. On Linux, `llm-run` also keeps its own program file in memory at start (best effort). Before that change, a stick simulated by a loop device switched to error through device-mapper made `llm-run` die with a bus error. With it, the same test passed in the page mode (idle and while the model loads) and in the terminal mode (idle): a clear message, no `llama-server` left and the stick unmounted correctly. The terminal mode while the model loads was not tested. Only on Linux (amd64 and arm64) does the check drop the cached pages of `pack.json` before it reads (`posix_fadvise`). On macOS and other Linux processor types the read may be served from the system cache, so detection may not fire when the stick is pulled, and pulling the stick has not been tried there. On Windows it was tested the same way, with a simulated removal in a virtual machine (the stick forced off with a dismount): in every test `llama-server.exe` was gone within 0.2 to 11 seconds. Usually `llm-run` printed the message above and exited with code 1; in some tests Windows itself ended `llm-run.exe` first (exit code 0xC0000006, because the program runs from the removed stick) and no message was shown. Stop the model before you remove the stick.

</details>

<details>
<summary>Linux and macOS</summary>

The steps are the same, with these changes: the programs have no `.exe` ending, paths use `/` (for example `/media/me/stick/pack`), you pass `--os linux` or `--os macos` (and `--arch amd64` or `--arch arm64`) to `add-runtime`, and the llama.cpp release you give it is a `.tar.gz` (which `add-runtime` reads directly; symbolic links inside it are turned into plain copies, because an exFAT stick cannot store links). `add-vcruntime` is only for Windows packs.

On a pack with Linux runtimes for both Intel or AMD and ARM PCs, `llm-run` is a small script that starts the program for the processor of the PC (`llm-run-linux-amd64` or `llm-run-linux-arm64`, both next to it): Linux does not run x64 programs on an ARM PC, so each processor needs its own program. Start it with `sh llm-run`, which also works on an exFAT stick that cannot mark files executable (the script then runs a copy of the program from a temporary folder). The script and the Intel or AMD program were tried only in an Ubuntu virtual machine (including a folder without the execute permission); the ARM program has not been tested on a real ARM PC, and nothing has been tried on a real exFAT stick. macOS does the same with `llm-run-macos` (a script) and `llm-run-macos-amd64` / `llm-run-macos-arm64`: it does not depend on Rosetta, and it tells an Apple chip with `sysctl hw.optional.arm64`; neither version has been tried on a real Mac. On a pack with one Linux processor, the launcher is called `llm-run` for Linux, `llm-run-macos` for macOS and `llm-run.exe` for Windows, so all three can sit in the same folder (the build output under `dist/darwin-*` keeps the name `llm-run`; `llm-wizard` writes the pack name). Apart from that virtual machine, this path is untested on a real Linux or macOS machine or a real stick; see [Status and limitations](#status-and-limitations) for what was measured. One more catch: exFAT has no execute permission bit, so starting the programs directly from an exFAT stick on Linux or macOS may not work (on Ubuntu 24.04 with a desktop, a simulated exFAT stick that the desktop mounted by itself ran the programs, but a `.sh` file did not run with a double click; macOS and a real stick are unverified, and a system that mounts the stick with `noexec` will refuse); you may have to copy the pack to the computer's own disk first.

</details>

## What it looked like on one PC

One real run, by hand, on 2026-11-29: Windows, CPU backend, llama.cpp release b12842 (the Windows CPU x64 zip, 25 MB). Each model started in about 5 s with a warm disk cache (the files had been read recently) and answered through the API.

<p align="center">
  <img src="docs/images/speed-chart.svg" alt="Bar chart of generation speed in tokens per second, measured once on one PC: Qwen3-0.6B on the CPU about 106, Nemotron 3 Nano 4B on a Vulkan GPU about 52.7, Nemotron 3 Nano 4B on the CPU about 25.6, Nemotron Nano 9B v2 on the CPU about 9.2. Single measurements, not a benchmark." width="100%">
</p>

| Model (Q4_K_M) | File size | Generation speed | RAM used |
|---|---|---|---|
| Qwen3-0.6B | about 0.4 GB | about 106 tokens/s | about 1.6 GB |
| Nemotron 3 Nano 4B | 2.7 GiB | about 25.6 tokens/s | about 3.2 GB |
| Nemotron Nano 9B v2 | 6.1 GiB | about 9.2 tokens/s | about 7.2 GB |

The same Nemotron 3 Nano 4B file was also run with the Vulkan runtime of the same release on that PC's NVIDIA laptop GPU (12 GB): about 52.7 tokens/s (against 25.6 on the CPU), with about 2.8 GiB of the card's memory in use and the card at 95% load while answering. Only one request was made, and the first one spent about 5 s processing a 36-token prompt, probably warming the GPU up, so treat this as a rough single sample.

**A second round, on 2026-12-23**, on one laptop: Intel Core Ultra 9 275HX (24 threads), 31 GB of memory, Windows 11, an NVIDIA GeForce RTX 5070 Ti Laptop GPU with 12 GB and the Intel integrated graphics. llama.cpp b13171 and the programs of release 0.1.0, through the chat endpoint: 200 tokens, temperature 0, the median of 3 runs after a warm-up.

| Where it ran | Qwen3-0.6B | Nemotron 3 Nano 4B |
|---|---|---|
| CUDA 13.5, RTX 5070 Ti | 432 tokens/s | 108 tokens/s |
| Vulkan, RTX 5070 Ti | 383 tokens/s | 95 tokens/s |
| Vulkan, Intel integrated graphics | 44 tokens/s | 9 tokens/s |
| CPU, automatic threads (24) | 38 tokens/s | 17 tokens/s |
| CPU, `--threads 16` | 94 tokens/s | 18.5 tokens/s |
| CPU, `--threads 8` | 89 tokens/s | 15 tokens/s |

On this CPU, which mixes fast and efficient cores, the automatic choice of 24 threads was much slower than 16 with the small model (38 against 94 tokens/s); with the 4B model the difference was small. If a model answers slowly on the CPU, try `--threads` with a lower number. Each Vulkan run was pointed at one card with the `GGML_VK_VISIBLE_DEVICES` variable. The NVIDIA runs used about 1.3 to 3.0 GB of that card's memory, which confirms the card; for the Intel runs the proof is only indirect (their speed differs from the CPU's, and `llama-server --list-devices` names that device `Intel(R) Graphics`).

These are single measurements on one PC. They are **not a benchmark**, they were **not measured from a USB stick**, and they are not guarantees: your speed depends on your processor and memory. Only that one PC was tried.

## How a pack is laid out

<p align="center">
  <img src="docs/images/pack-layout.svg" alt="Layout of a pack folder: pack.json, llm-run.exe, a models folder with a GGUF file, bin/windows/cpu with llama-server.exe and the rest of the release's files, a licenses folder and a data folder created while running" width="100%">
</p>

<details>
<summary>Text version of the layout</summary>

```
pack/
|-- pack.json                         the list of what is inside, with sizes and hashes
|-- llm-run.exe                       the launcher (llm-run on Linux, llm-run-macos on macOS)
|-- models/
|   `-- Qwen3-0.6B-Q4_K_M.gguf        one file per model
|-- bin/
|   `-- windows/
|       |-- cpu/                      llama-server.exe and its files (and the Visual C++ DLLs)
|       `-- vulkan/                   another backend, if you added one
|-- licenses/
|   |-- llama.cpp-LICENSE.txt         license of the runtime
|   |-- vcruntime-NOTICE.txt          notice about the Microsoft DLLs, after add-vcruntime
|   `-- <model id>-LICENSE            license of a model, when one was found or given
`-- data/                             created while running; caches, temp files and logs
    `-- logs/llama-server.log
```

</details>

| Part | What it is |
|---|---|
| `pack.json` | A plain text file (JSON) that lists every model and every runtime in the pack, with file sizes and hashes. `llm-pack` writes it; you do not need to edit it. `llm-run` reads it to know what it can start. |
| `models/` | The GGUF model files. |
| `bin/<os>/<backend>/` | One runtime per system and backend, for example `bin/windows/cpu/`. A pack can hold several, so one stick can serve different PCs. A runtime folder holds one processor architecture. For Windows, the Intel or AMD (x64) runtimes stay in `bin/windows/<backend>/` and the ARM ones go in `bin/windows-arm64/<backend>/`, so one pack can serve both kinds of PC. Linux and macOS work the same way (`bin/linux/<backend>/` and `bin/macos/<backend>/` for Intel or AMD chips, `bin/linux-arm64/<backend>/` and `bin/macos-arm64/<backend>/` for ARM or Apple chips). |
| `licenses/` | The license texts that `llm-pack` copies in, so a pack you pass on carries its legal notices. |
| `data/` | Where `llm-run` points the engine's caches, temporary files and logs. You can delete it at any time; it is created again when needed. |
| `llm-run` | The launcher (`llm-run.exe` on Windows, `llm-run-macos` on macOS). Keep it next to `pack.json`, or start it with `--pack <folder>`. |

<details>
<summary>More about the data folder</summary>

`llm-pack` also uses `data/tmp` for short-lived work while it builds the pack, for example the resumable download of `add-hf`. While it runs, `llm-run` points the temp, home, config and cache locations of the engine at folders inside `data/`, to keep the host PC as clean as possible. What the real llama-server writes elsewhere has not been checked. The log of the last runs is `data/logs/llama-server.log`.

</details>

## FAQ

<details>
<summary>What is GGUF?</summary>

GGUF is a file format for language models. One `.gguf` file holds the whole model (its learned numbers and the settings needed to use them). llama.cpp reads GGUF files. Model sites such as Hugging Face host many of them, usually in several sizes. Names like `Q4_K_M` in a file name tell you how strongly the model was compressed: a smaller number means a smaller file, with some loss of quality.

</details>

<details>
<summary>What is a backend (cpu, cuda, vulkan)?</summary>

A backend is the part of the engine that does the math, and it decides which chip does the work. `cpu` uses the main processor and works on every PC, but it is the slowest. `cuda` uses an NVIDIA graphics card. `vulkan` uses a graphics card through Vulkan, a graphics standard that many cards support, including AMD, Intel and NVIDIA ones. `llm-run` picks one for you: CUDA if it finds an NVIDIA card and the pack has a CUDA runtime, otherwise Vulkan if it finds the Vulkan loader or any graphics card on the PC and the pack has a Vulkan runtime, otherwise the CPU. You can override the choice in the selector page or with `--backend`.

<p align="center">
  <img src="docs/images/backend-choice.svg" alt="How llm-run picks a backend: if an NVIDIA card is found and the pack has a CUDA runtime, it uses CUDA; otherwise, if the Vulkan loader is found and the pack has a Vulkan runtime, it uses Vulkan; otherwise it uses the CPU, which works on every PC and is the slowest. You can always override the choice." width="100%">
</p>

</details>

<details>
<summary>Do I need a GPU?</summary>

No. The CPU backend works on any PC. A graphics card (GPU) makes the model answer faster, but only if the whole model fits in the card's memory. `llm-run` only asks for full GPU use when the model fits (it does not offer partial offload, which splits the model between GPU and CPU). If the model does not fit, or the card's memory cannot be measured, `llm-run` sends no layer count and leaves the choice to llama-server, whose behaviour depends on its version and has not been checked, so a GPU backend may still use the card partly or fully. That case has not been tried on real hardware. Choosing the `cpu` backend is the only way to be sure the GPU is not used. `llm-run --list` shows what it found and which backend it recommends.

</details>

<details>
<summary>Can I use any model?</summary>

Any model in GGUF format, as long as the llama.cpp release you packed knows how to run it. `llm-pack` only checks that the file name ends in `.gguf`. It does not convert or compress models: if a model is not available as GGUF, this project cannot use it yet. The model must also fit in the memory of the PC. As a rough guide, count the file size plus some extra. A good tiny model for testing is `Qwen3-0.6B-Q4_K_M.gguf` from `unsloth/Qwen3-0.6B-GGUF` (about 0.4 GB). A larger example is Nemotron 3 Nano 4B from `unsloth/NVIDIA-Nemotron-3-Nano-4B-GGUF` (2.7 GiB, about 2.9 GB, at Q4_K_M). Speed and memory numbers for these and one more model are in [What it looked like on one PC](#what-it-looked-like-on-one-pc). Always read a model's license before you use it or share a pack.

</details>

<details>
<summary>Does it need internet?</summary>

Building a pack needs internet only for `add-hf` and for `add-runtime --url`. `add-model`, `add-runtime --archive` and `add-vcruntime` work offline. (`add-runtime --url` also downloads the LICENSE of an official llama.cpp release when the archive has none.) Running a pack does not need internet: the model is a file on the stick, and the chat page and the API are served from your own PC.

</details>

<details>
<summary>Does it work offline after packing?</summary>

Yes. Once the pack is built, you can unplug the network and run it. Nothing in `llm-run` downloads anything. (See [Status and limitations](#status-and-limitations) for what was and was not tested.)

</details>

<details>
<summary>Does the PC need anything installed?</summary>

The Windows llama.cpp programs need the Microsoft Visual C++ runtime DLLs (for x64: `vcruntime140.dll`, `vcruntime140_1.dll`, `msvcp140.dll`; for arm64 only `vcruntime140.dll` and `msvcp140.dll`). Many PCs may already have them (this is not verified), but a clean one may not. `llm-pack add-vcruntime` copies them from the PC that builds the pack into the pack, next to `llama-server.exe`. They are Microsoft's files and stay under Microsoft's terms: check that you may share them before you hand the pack to someone. It was tried once in a clean Windows 11 virtual machine, first without and then with `add-vcruntime`; it has not been tried on a physical PC.

</details>

<details>
<summary>Does it need administrator rights?</summary>

The programs do not ask for administrator rights, except the optional "Format a drive..." button of the wizard (Windows only), which uses Windows' own permission prompt. The one real test of the programs was run in a normal session. A company policy or antivirus may still block programs on removable drives. One such rule, a Microsoft Defender rule against unsigned programs on USB drives, was measured in virtual machines and does block `llm-run.exe` (see [Security and antivirus](docs/security-and-antivirus.md)); other policies and antivirus products have not been tested.

</details>

<details>
<summary>How much memory does it use?</summary>

About the size of the model file plus some working memory that grows with the context size (`--ctx`, default 8192 tokens, one slot). In a test on one Windows PC with the CPU backend, the memory use was about 1.6 GB for a 0.4 GB model, 3.2 GB for a 2.7 GiB model and 7.2 GB for a 6.1 GiB model. These are single measurements, not guarantees. If the model does not start, try a smaller `--ctx` or a smaller model.

</details>

<details>
<summary>Is it safe to share a pack?</summary>

Check four things first. 1) The model's license must allow it: many models restrict redistribution. Read the license of every model in the pack. 2) Delete the `data/` folder, because it holds logs and caches from your own runs. 3) Run `llm-pack verify` on the copy you hand over. 4) The license of the programs is noncommercial: handing them to a company, or using them for paid work, needs a commercial license (see [License](#license)). A pack also contains programs (llama-server and `llm-run`) that the person will run, so only give packs to people who trust you, and only run packs from sources you trust. The programs are not code-signed, so antivirus software may warn about them: see [Security and antivirus](docs/security-and-antivirus.md).

</details>

<details>
<summary>Why exFAT?</summary>

Many USB sticks are formatted as FAT32, and FAT32 cannot hold a file of 4 GiB or more. Many models are bigger than that. Format the stick as exFAT or NTFS instead (formatting erases the stick). On Windows the wizard can do it for you: step 1 has a "Format a drive..." button that asks you to type the drive letter before it erases anything and needs administrator permission, which Windows asks for itself. On Windows and Linux, `llm-pack` refuses to add a model of 4 GiB or more to a FAT32 drive and tells you so (the Linux check has only been tried against made-up mount tables; on macOS it does not detect the drive type, so the copy would simply fail). exFAT also works on Windows, Linux and macOS, so one stick can serve all three; NTFS is fine on Windows, but macOS can usually only read it.

</details>

<details>
<summary>How big should the stick be?</summary>

Add up the model files, the runtime folders and some free space. A CPU runtime folder is small compared with a model. A CUDA runtime folder is much larger, because it includes the CUDA libraries; `llm-pack` refuses to unpack runtime archives that total more than 2 GiB. While you build the pack, you also need some temporary room: `add-hf` downloads the model into `data/tmp` inside the pack and then moves the file into `models/`, so it needs room for the model only once. For the tiny test model, any 4 GB stick is enough. For a 2.9 GB model with a CUDA runtime, aim for 16 GB or more.

> [!TIP]
> Build the pack on your PC's disk and then copy the finished folder to the stick: it is faster, because USB sticks are slow at many small writes. Run `llm-pack verify` on the copy.

</details>

<details>
<summary>Can two models live on one stick?</summary>

Yes. Run `add-hf` or `add-model` once for each model. The selector page lists them all. Only one model runs at a time: to switch, stop `llm-run` and start it again. When the pack holds more than one model, `llm-run` without the selector page needs `--model <id>`.

</details>

<details>
<summary>How do I use it from another program through the API?</summary>

`llm-run` prints the address when the model is ready (for example `Ready: http://127.0.0.1:51234/`). The server follows the OpenAI format, so the chat endpoint is that address plus `v1/chat/completions`. For example, with curl on Linux, macOS or Windows with Git Bash:

```
curl http://127.0.0.1:51234/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{"messages": [{"role": "user", "content": "Say hello in five words."}]}'
```

In Windows PowerShell:

```
Invoke-RestMethod -Uri http://127.0.0.1:51234/v1/chat/completions -Method Post -ContentType "application/json" -Body '{"messages": [{"role": "user", "content": "Say hello in five words."}]}'
```

`/v1/models` lists the model under its pack id, for example `qwen3-0.6b-q4_k_m`. Use your own port instead of `51234`. Libraries that talk to an OpenAI-style API only need the base address `http://127.0.0.1:51234/v1`; a key is not required. The server listens only on `127.0.0.1`, so only programs on the same PC can reach it. It has no password, so any program on that PC can use it while it runs. These endpoints are provided by llama-server itself; see the llama.cpp documentation for everything it offers.

</details>

<details>
<summary>Can the model use tools, skills or MCP?</summary>

The pack holds the model file and the engine, plus two folders that are empty on purpose: `skills/` (Markdown instructions the model can read) and `mods/` (reserved; nothing in it is run). There are no agents or memory in it. Any client that speaks the OpenAI format can use the API. Whether a model can call tools depends on the model and its chat template; `llm-run` always starts the server with `--jinja`. Tried once on 2026-11-29: Nemotron 3 Nano 4B, given a made-up `get_weather` function through `/v1/chat/completions`, asked for it correctly (`{"city":"Madrid"}`) and then used the result in its answer. That is one test with one tool and one model; the other models were not tried, and smaller models are generally less reliable at this. llama-server also has experimental built-in tool and MCP options (`--tools`, `--mcp-servers-config`) that `llm-run` exposes only in part: `llm-run --skills` turns on the three read-only tools (`read_file`, `file_glob_search`, `grep_search`) and never the ones that write files or run commands, nor MCP servers. They can read any file your user can read, not only the pack, so use them only with models you trust. Off by default; tried on 2026-12-16 with Nemotron 3 Nano 4B on Linux, which called `read_file` by itself and used the file in its answer (a host file by absolute path and a skill by relative path); Qwen3 0.6B did not call the tools reliably. A skill (instructions a program loads into the prompt) takes space in the context, so a long one may need a bigger `--ctx`.

</details>

<details>
<summary>Where do my chats go?</summary>

The chat page runs in your web browser, and the browser keeps the conversation list (this follows how the llama.cpp chat page works). A browser stores it per address (host plus port). By default `llm-run` opens your normal browser, so the list stays on that PC and nothing from the browser is written to the stick. `llm-run` asks for the fixed port 18420 when it is free (another free port otherwise, and it says so), so the list found at that address is the same each time on one PC.

To make the chats travel with the stick, start `llm-run --stick-browser`. It then opens Chrome, Brave or Chromium with a profile kept inside the pack, in `data/browser`. Know what that means before you use it:

- The chats are stored in that folder unencrypted. Anyone who gets the stick can read them. Delete `data/browser` to erase them, and close the browser window before you remove the stick.
- Never sign in to an account (Microsoft, Google, anything) in that window, and do not turn sync on: whatever the browser then keeps would be written onto the stick. Microsoft Edge is never used for this, because it signs a new profile in with the Windows account of the PC by itself, which put the person's own data on a test stick; no command-line option stops that. If `llm-run` finds an account or sync in the profile, it does not use it and tells you to delete it.
- It has not been checked on every browser or stick format.

The browser is the host's own and may keep traces on that PC: portable-llm only controls what the engine and this profile write. The pack's `data/` folder holds the engine's cache, temporary files and its log (`data/logs/llama-server.log`), which records the server's messages.

</details>

## Troubleshooting

| Symptom | Likely cause | What to do |
|---|---|---|
| `this pack has no runtime for windows/amd64` (or another system name) | The pack has no runtime for the system you are on, for example a Windows-only pack on a Mac, or a Windows pack with no runtime added yet. | Run `llm-pack list <pack>` to see which runtimes it has. Add one with `add-runtime`, with the right `--os` and `--arch`. Packs for other systems are untested. |
| `pack.json was not found in ...` when you start `llm-run` | `llm-run` is not in the pack folder. | Copy `llm-run` next to `pack.json`, or start it with `--pack <folder>`. |
| `model file ... is missing` or `model "x" is not in this pack` | The pack is incomplete or damaged, or the id has a typo. | Run `llm-run --list` to see the ids. Run `llm-pack verify <pack>`. Copy the pack again if files are missing. |
| `has N bytes but pack.json says M` when you start | The copy to the stick was cut short, often because the stick is full. | Copy the pack again and run `llm-pack verify <pack>`. |
| `SHA-256 mismatch`, `the downloaded file is corrupt`, or `is corrupted: SHA-256 is ...` | The file changed or was damaged: a bad download, a bad copy, or a faulty stick. | Download or copy it again. If it keeps happening, try another stick or another USB port. If you passed `--sha256`, check that the value is the one for that exact file. |
| `hf: access denied (HTTP 401)` or `(HTTP 403)` from `add-hf` | The model needs you to accept its license on its Hugging Face page, or it needs a login. | Open the model page on Hugging Face, log in and accept the license. Then create an access token in your Hugging Face account settings and set it before running `add-hf`. In PowerShell: `$env:HF_TOKEN = "your-token-here"`. In cmd: `set HF_TOKEN=your-token-here`. On Linux and macOS: `export HF_TOKEN=your-token-here`. The token is only read from this variable: there is no command-line option for it, on purpose. |
| `port N on 127.0.0.1 is already in use` | Another program, or an older `llm-run`, uses that port. | Close the other program, choose another port, or leave the port empty to use any free one. |
| The antivirus warns about, blocks or deletes `llm-run`, `llm-pack` or `llama-server` | The programs are not code-signed, and antivirus tools are suspicious of unknown programs that start servers. This has not been tested against real antivirus products yet. | Do not switch your antivirus off. Build the programs yourself from this source, or compare their hashes with `dist\SHA256SUMS` (written by `scripts\build.ps1`). Download llama.cpp only from its official releases page. Read [Security and antivirus](docs/security-and-antivirus.md). |
| Very slow start from a USB 2 stick | The model is read from the stick, and USB 2 is slow (a few tens of MB per second at best). A 2.9 GB model can take minutes to load. | Wait. The selector page waits up to 5 minutes for the model, and `--model`/`--backend` mode waits up to 10 minutes. Use a USB 3 stick and a USB 3 port. Or copy the pack to the PC's own disk. |
| `llama-server stopped before it became ready` | Often not enough memory for this model, or a backend that does not suit this PC. | Read the last lines of the log that `llm-run` prints (also in `data/logs/llama-server.log`). Try a smaller model, a smaller `--ctx` (for example `--ctx 4096`), or choose `cpu` as the backend. |
| `llm-pack verify` prints `verify FAILED: N problem(s)` | A model file is missing, has the wrong size or hash, a license file is missing, or a runtime has no `llama-server`. `verify` exits with code 1. | Read the list it prints, one problem per line. Re-add the model or the runtime with `llm-pack`, or copy the pack again from a good source. |
| `add-runtime` says `llama-server.exe was not found in the extracted files` | The archive is not a llama.cpp release for that system, or (for CUDA) the extra DLL zip is missing. | Download the right file for your system and backend from the releases page, and for CUDA also pass the matching DLL zip with `--extra-archive`. |
| `add-runtime` says `the archive contains no LICENSE file` | The official Windows zip has no LICENSE, and you gave a file with `--archive` (or an address that is not an official llama.cpp release). | Copy the `LICENSE` file from the llama.cpp repository into a text file and pass it with `--license <path>`. With `--url` and an official release address, `llm-pack` downloads it for you. |
| Windows says that `VCRUNTIME140.dll`, `VCRUNTIME140_1.dll` or `MSVCP140.dll` is missing, or `llama-server` stops at once on a PC | The PC does not have the Microsoft Visual C++ runtime. This is the expected cause; it was seen once in a clean virtual machine, but not on a physical PC. | On the PC that builds the pack, run `llm-pack add-vcruntime <pack>` (run it again after every `add-runtime` for that backend), then copy the pack again. Or install the Microsoft Visual C++ Redistributable on the PC. |
| The model runs but the GPU is not used | The pack has no CUDA or Vulkan runtime for this system, no GPU was found, its memory could not be measured, or the model is bigger than the GPU memory (plus about 20% extra). In the last two cases `llm-run` sends no GPU layer count and leaves the choice to llama-server, so what happens then depends on its version and has not been tested on real hardware. | Run `llm-run --list`: it prints the recommended backend and the reason. Add a CUDA or Vulkan runtime with `add-runtime`. Try a smaller model, or a more compressed file of the same model. Choose `cpu` if you need to be sure the GPU stays unused. |

## Status and limitations

portable-llm is in early development. Be careful with what you trust.

<p align="center">
  <img src="docs/images/status-board.svg" alt="What has and has not been tested. Tested: unit and end-to-end tests with a fake server; real llama.cpp and three real models on Windows (CPU); Vulkan on one NVIDIA laptop GPU; CUDA, and Vulkan on an NVIDIA RTX laptop GPU and on Intel graphics, measured on 2026-12-23 (AMD only as a report of the owner); tool calling with one model; the wizard against the real GitHub and Hugging Face; the server stopping when llm-run is killed. Partly tested: Linux, and macOS on a GitHub Actions runner only. Not tested: a clean physical Windows PC, slow USB sticks and real exFAT or NTFS sticks (one FAT32 stick was tried on one Windows PC), a person using the wizard in a browser, and antivirus reaction to the unsigned programs." width="100%">
</p>

| Area | State |
|---|---|
| Unit tests and an end-to-end test with a fake server in place of llama-server and a fake model file | Tested (the CI workflow is set up for Windows, and for Ubuntu and macOS as jobs that may fail without blocking) |
| Killing `llm-run` takes the model server down with it, on Windows | Tested, with a fake server |
| Real llama.cpp and real models on Windows, CPU backend | Tested once, on one PC (2026-11-29, three models, see [What it looked like on one PC](#what-it-looked-like-on-one-pc)) |
| A clean Windows PC (or VM) without the Visual C++ runtime, first without and then with `add-vcruntime` | Tried once in a clean Windows 11 25H2 virtual machine: it works there. Not tested on a physical PC |
| Windows on ARM (arm64) | Tried once on a Windows 11 ARM64 CI runner (a GitHub-hosted virtual machine, 2026-12-07): llama.cpp b13046 with the `win-cpu-arm64` runtime and Qwen3-0.6B started and answered, and `go test ./...` passed. Not tried on a physical ARM PC |
| Tool calling through the API | Tested once, with Nemotron 3 Nano 4B and one made-up function; not tried with other models |
| Vulkan backend on real graphics cards | Measured on 2026-12-23 on one laptop (Intel Core Ultra 9 275HX, Windows 11, llama.cpp b13171): on its NVIDIA GeForce RTX 5070 Ti Laptop GPU (12 GB), about 383 tokens/s with Qwen3-0.6B and 95 with Nemotron 3 Nano 4B; on the Intel integrated graphics of the same laptop, about 44 and 9 tokens/s, less than the CPU with a good thread count. See "What it looked like on one PC". The owner also reports that it worked on an AMD PC with Windows 10 and Windows 11; the card, the model and the speed were not recorded |
| CUDA backend | Measured on 2026-12-23 on the same laptop with the llama.cpp b13171 CUDA 13.5 build: about 432 tokens/s with Qwen3-0.6B and 108 with Nemotron 3 Nano 4B (GPU memory in use: about 1.5 and 3.0 GB). Only that CUDA build and that card were tried |
| A real USB stick | Tried once: a FAT32 stick on one Windows PC (2026-12-13) ran a pack, and the chat list was kept on it. That test also showed that Edge signed the profile on the stick in with the Windows account of the PC, so Edge is no longer used for the profile on the stick (see "Where do my chats go?"). Not tested: slow sticks, a real exFAT or NTFS stick, a real stick on Linux or macOS |
| Linux and macOS | Linux: one real model (Qwen3-0.6B Q8_0) was run on the CPU with llama.cpp b13032 on one x64 VM (2026-12-07), also from a FAT32 disk image. The system needed `libgomp1`. No graphics card and no real USB stick there. Also, on Ubuntu 24.04 with a desktop, a pack on an exFAT image standing in for a stick was created, verified and started (2026-12-07); a `.sh` file on it does not run with a double click. On 2026-12-13, with the programs of the release candidate, a new pack was built from scratch with `llm-pack` on a simulated exFAT stick that the desktop mounted by itself (no `noexec`); `llm-run` started from it, the model answered, Ctrl+C left no `llama-server`, the stick unmounted cleanly, `--skills` worked and the wizard page answered. That machine had only Firefox, so the chat list stayed on it. macOS: measured on a GitHub Actions runner (macOS 26.7.2, arm64), not on a real Mac or a real stick. `go test ./...` passes. A pack on an exFAT disk image was built and verified, `llm-run` started from it and the model answered. Ctrl+C left no `llama-server`; `kill -9` of `llm-run` left one running. The image could not be ejected while `llm-run` was open. `llm-run` and `llama-server` are ad-hoc signed, with no TeamIdentifier, and `spctl` rejects a copy marked as downloaded (indicative only). That run was done when the launcher was still called `llm-run` (on the pack it is now `llm-run-macos`). Not tried: double click, Gatekeeper dialogs, other macOS versions |
| Pulling the USB stick while `llm-run` runs | Linux: tested with a loop device switched to error through device-mapper (a simulated stick), in the page mode (idle and while loading) and in the terminal mode (idle); the terminal mode while loading was not tested. Windows: tested with a simulated removal in a virtual machine (forced dismount): `llama-server.exe` was always gone within 0.2 to 11 seconds; usually the message and exit code 1, sometimes Windows ended `llm-run.exe` first without a message. macOS and other Linux processor types: the read may be served from the system cache (the cached pages are dropped only on Linux amd64 and arm64), so detection may not fire; pulling the stick has not been tried there |
| `llm-wizard` (the build page) | Tested end to end by automated tests against fake GitHub, license and Hugging Face servers. Run once against the real GitHub and Hugging Face (2026-11-30: it built a Windows CPU pack with Qwen3-0.6B), driven by a script, not by a person in a browser. Not tried with a real USB stick. The format button was tried only on a virtual USB disk in a virtual machine, with an already elevated session: Windows' permission prompt (UAC) and a real stick were not tried |
| Signed programs | Not signed: Windows may warn. Windows Defender raised no alert on the PC where the release candidates were built and run (2026-12-16); other antivirus products and SmartScreen have not been checked |
| Defender rule "Block untrusted and unsigned processes that run from USB" | Measured in virtual machines: without the rule `llm-run` starts; with it `llm-run.exe` gets "Access denied" (event 1121). On such PCs, ask IT for an exception. See [Security and antivirus](docs/security-and-antivirus.md) |

Other known limitations:

- `llm-run` asks for full GPU use only when the model fits. Partial offload is manual, with `--gpu-layers` in direct mode, and has not been tried on a real graphics card.
- No conversion and no quantization: you need a ready-made GGUF file.
- `llm-run` has `--ctx`, `--threads` and `--gpu-layers`; the last two work only in direct mode.
- One model runs at a time.
- The server only listens on `127.0.0.1` and has no password.
- On macOS the model server is not tied to the launcher: if `llm-run` is killed, `llama-server` may keep running. Windows and Linux have that protection.
- exFAT has no execute permission bit. On Ubuntu 24.04 with a desktop, a pack on a simulated exFAT stick started, but a `.sh` file does not run with a double click. A real stick, double click on macOS and Gatekeeper dialogs have not been checked.
- `add-vcruntime` copies the Visual C++ files from the PC that builds the pack. They stay under Microsoft's terms, and you are responsible for checking that you may share them.

More detail on risks and on antivirus software is in [Security and antivirus](docs/security-and-antivirus.md).

## Contributing and security

Bug reports, test results and suggestions are welcome as issues: see [CONTRIBUTING.md](CONTRIBUTING.md) and the [Code of Conduct](CODE_OF_CONDUCT.md). Pull requests are limited to collaborators for now. To report a vulnerability, follow [SECURITY.md](SECURITY.md). Changes are recorded in [CHANGELOG.md](CHANGELOG.md).

## License

portable-llm is released under the [PolyForm Noncommercial License 1.0.0](LICENSE): **free for personal use, study, research, hobby projects and noncommercial organizations. Companies and any commercial use need a commercial license**: see [Commercial license](docs/commercial-license.md). The source is available, but this is not an open-source license. See [NOTICE.md](NOTICE.md) for third-party software and trademarks. Models and the llama.cpp runtime keep their own licenses, which are not changed by this project: see [Models and licenses](docs/models-and-licenses.md).
