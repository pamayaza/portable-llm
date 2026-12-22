# Usage guide

This guide takes you from an empty USB stick to a chat with a language model running on your own PC. Nothing is installed on the PC. Everything the model needs travels in one folder on the stick.

Three small programs do the work:

- `llm-pack` builds and checks the folder. You use it once, when you prepare the stick.
- `llm-run` starts the model from that folder. You use it every time you want to chat.
- `llm-wizard` builds the folder for you from a page in your browser, as an easier way to do what `llm-pack` does (see "The wizard (llm-wizard)" below).

A few words you will meet, explained once:

- **Language model**: a program-like file that has learned to write text. You send it a question and it writes an answer.
- **GGUF**: the file format these models are stored in. A GGUF file ends in `.gguf` and is usually between a few hundred megabytes and many gigabytes.
- **llama.cpp**: a free program that can load a GGUF file and answer questions with it. Its server part is called `llama-server`. "Runtime" in this guide means a copy of llama.cpp.
- **Pack**: the folder this project builds. It holds one or more models, one or more runtimes, license texts and a small file called `pack.json` that lists them all.
- **Backend**: the part of the PC that does the heavy calculation. This guide uses three: `cpu` (the normal processor, works everywhere, slowest), `cuda` (NVIDIA graphics cards) and `vulkan` (a graphics standard that many graphics cards from several makers support). A graphics card is also called a GPU. A pack can hold several backends, and `llm-run` picks one.

What has been checked so far: the whole flow (build a pack, launch it, call the API) is tested automatically with a fake `llama-server`. On 2026-11-29 it was also run once by hand on one Windows PC, with the CPU backend, the real llama.cpp release b12842 and three real models (Qwen3-0.6B, Nemotron 3 Nano 4B and Nemotron Nano 9B v2, all Q4_K_M); each started in about 5 seconds with a warm disk cache and answered through the API. That is one PC, not a guarantee. These things have not been checked yet and may need your help to confirm: a clean Windows PC without the Visual C++ runtime, a real USB stick, a real Mac (macOS was only tried on a GitHub Actions runner, see "Linux and macOS" below), and how Windows security software reacts to the programs. On Linux, one real model was run on the CPU on one virtual machine (2026-12-07); it needed the system library `libgomp.so.1` (package `libgomp1` on Debian and Ubuntu). Windows is the system this guide is written for. See [security-and-antivirus.md](security-and-antivirus.md) for the antivirus question and [architecture.md](architecture.md) for how the pieces fit together.

## Before you start

You need:

- **A Windows PC** to build the pack and to run it. Windows 64-bit (x64) is the tested system.
- **A USB stick, or any drive you can carry**, big enough for the model, the runtime, and some working space (see "Prepare the stick"). It must be formatted as exFAT or NTFS.
- **Go, only if you build the programs from source.** Go is the programming language this project is written in. The file `go.mod` in the repo asks for Go 1.27.4 or newer. If someone gives you ready-built `llm-pack.exe` and `llm-run.exe`, you do not need Go.
- **A llama.cpp release archive.** Releases are at <https://github.com/ggml-org/llama.cpp/releases>. They include Windows x64 builds (zip files) for CPU, CUDA and Vulkan. Pick the one that matches the backend you want. A CUDA build also needs the matching "CUDA DLL" zip from the same release page (DLLs are helper libraries that the CUDA build loads). You pass that second zip with `--extra-archive`, shown below. You can also let `llm-pack` download the archive for you with `--url`. If you download files yourself, keep them on your PC, not on the stick.
- **For a Windows pack, the Visual C++ runtime on the PC that builds it.** The llama.cpp programs need Microsoft DLLs (three for x64, two for arm64), and `llm-pack add-vcruntime` copies them from this PC into the pack. Many Windows PCs may already have them (not verified). See "5. add-vcruntime" below.
- **A model in GGUF format**, either a `.gguf` file you already have, or the name of a Hugging Face repository that has one. Hugging Face is a website that hosts models.

A good first model for a test is small, so it downloads fast and runs on almost any PC:

- Hugging Face repository `unsloth/Qwen3-0.6B-GGUF`, file `Qwen3-0.6B-Q4_K_M.gguf`. It is about 0.4 GB.

A larger example is Nemotron 3 Nano 4B, repository `unsloth/NVIDIA-Nemotron-3-Nano-4B-GGUF`, roughly 3 GB at the `Q4_K_M` level (check the exact size on the model page). ("Q4_K_M" is a compression level: the model is stored with fewer bits per number, so the file is smaller and the answers are slightly less precise.)

Every model has its own license. It may limit what you can do with it, including giving a pack to someone else. Read the license of each model before you share a pack. See [models-and-licenses.md](models-and-licenses.md).

## Prepare the stick

### Pick the right format

A drive has a "file system", which is the way it organizes files. The old one called FAT32 cannot store any single file of 4 GB or more. Many models are bigger than that. Use **exFAT** or **NTFS** instead. exFAT also works on Linux and macOS, which matters if you carry the stick between systems. NTFS is the usual Windows choice, but macOS normally only reads it.

`llm-pack add-model` knows about this. On Windows and Linux, if the pack is on a FAT32 drive and the model is 4 GiB or larger, it stops with a message telling you to format the stick as exFAT or NTFS. It does not stop for smaller models. `add-hf` makes the same check with the size announced by Hugging Face, before it downloads the model.

### Check the format on Windows

1. Plug in the stick and open File Explorer.
2. Click "This PC" in the left column.
3. Right-click the stick and choose "Properties".
4. Look at the line "File system". It says FAT32, exFAT or NTFS.

If you prefer PowerShell, replace `E` with the stick's drive letter:

```
Get-Volume -DriveLetter E
```

The file system column (named `FileSystem` or `FileSystemType`, depending on your PowerShell) shows the format.

### Change the format, if needed

Formatting erases everything on the stick. Copy anything you want to keep somewhere else first.

1. In File Explorer, right-click the stick and choose "Format...".
2. In "File system", choose exFAT (or NTFS).
3. Leave "Quick Format" ticked, then press Start.

### How much space

You need room for the model file, the runtime, and the logs and caches that the model server writes into the pack while it runs. Add some margin. A rule of thumb: stick size = model file + runtime + working space. A CPU runtime is small. A CUDA runtime with its DLL zip is much bigger, but `add-runtime` refuses more than 2 GiB of unpacked data per command. For example, the 0.4 GB test model plus a CPU runtime fits easily on an 8 GB stick, and so does the roughly 3 GB model. During building, some commands also use temporary space on the stick:

- `add-hf` downloads the model into a work folder inside the pack (`data\tmp`) and then moves the file into `models\`. The move is a rename on the same drive, so the model is never stored twice and you need room for it only once. The work folder is removed when it succeeds.
- `add-runtime` unpacks the archive into a work folder inside the pack before swapping it in. If you replace an existing runtime, the old and the new one are both on the stick for a moment. With `--url`, the downloaded archive is also kept in a work folder inside the pack until the command ends.

If space is tight, build the pack in a folder on your PC and copy the whole folder to the stick afterwards. `pack.json` stores paths relative to the pack folder, so a copied pack stays valid. Run `llm-pack verify` on the copy to be sure it arrived intact. (Building a pack on a PC disk and copying it has not been tried on a real stick yet.)

## Build the tools

Skip this section if you already have `llm-pack.exe` and `llm-run.exe` (and `llm-wizard.exe`, if you want the wizard).

First get the source: on the repository page, either download the ZIP and unpack it, or run `git clone`. Then install Go from <https://go.dev/dl/> and check it with `go version` in a new PowerShell window; if PowerShell says `go` is not recognized, Go is not installed or not on the PATH. Open PowerShell in the repo folder (the one that contains `go.mod`).

### Option 1: the build script

```
powershell -NoProfile -File scripts\build.ps1
```

This builds the three programs for every system the project targets, and writes the results into the `dist` folder. It deletes the old contents of `dist` first (only the `dist` folder of this repo). It also writes `dist\SHA256SUMS`, a list of fingerprints of the built files.

For Windows the programs land here:

```
dist\windows-amd64\llm-pack.exe
dist\windows-amd64\llm-run.exe
dist\windows-amd64\llm-wizard.exe
```

The folders for the other systems are `dist\linux-amd64`, `dist\linux-arm64`, `dist\darwin-amd64` and `dist\darwin-arm64`. (`darwin` is the name Go uses for macOS.) Windows is the system tested most; one real model has run on Linux, and one on a macOS CI runner (see "Linux and macOS" below). None of them has been tried on a real stick. On the pack, the macOS launcher is renamed `llm-run-macos` (the build folder keeps `llm-run`).

If Windows refuses to run the script, use option 2.

### Option 2: plain Go commands

`go build ./...` checks that everything compiles, but when it builds several programs at once it does not keep the results. To get the programs, name each one and say where to put it (`llm-wizard` is only needed for the wizard):

```
go build -o dist\windows-amd64\llm-pack.exe .\src\cmd\llm-pack
go build -o dist\windows-amd64\llm-run.exe .\src\cmd\llm-run
go build -o dist\windows-amd64\llm-wizard.exe .\src\cmd\llm-wizard
```

Create the folder first if it does not exist yet: `New-Item -ItemType Directory -Force dist\windows-amd64`. The `dist` folder is not part of the repository: it is ignored by git and nothing you build is ever committed.

## The wizard (llm-wizard)

`llm-wizard` is the easier way to make a stick. It does what the `llm-pack` commands in the next section do, but you click instead of typing. It is new: it has been tested by automated tests against fake servers and once against the real GitHub and Hugging Face (driven by a script, not by a person in a browser), but not yet with a real USB stick, so if anything goes wrong, the commands in "Create the pack" still work and are the reference.

### Start it

Double-click `llm-wizard.exe`, or run it from a terminal:

```
.\llm-wizard.exe
```

A console window opens and prints what the program is, `Press Ctrl+C to stop.` and an address such as `http://127.0.0.1:50321/#k=0123...`. Your browser opens that address by itself; if it does not, copy the whole address, including the part after `#k=`, into your browser. The address works once: it carries a one-time code that the page trades for its real key. If you close the tab or the address was used, stop the wizard (Ctrl+C) and start it again. Leave the console window open while you use the page.

| Option | Meaning |
|---|---|
| `--no-browser` | do not open a browser; only print the address |
| `--port <n>` | use this port (1024-65535) for the page; the default is any free port |
| `--help` | print the options |

Exit codes follow `llm-run`: 0 after a normal stop, 1 for an error (for example a port that is already in use), 2 for a mistake on the command line, 130 when it was interrupted and could not stop cleanly.

### The four steps

1. **Where.** The page lists the drives it finds. A USB stick is marked as such; the drive that holds Windows and fixed disks carry a warning. You can also type a folder instead. The folder must already exist, and it must not be the root of the system drive, a network path or the folder of the wizard itself. The wizard creates one new folder named `pack` inside it and puts everything there. It warns about FAT32 (files of 4 GiB or more do not fit) and about little free space.
2. **Runtimes.** Choose the llama.cpp release (the page suggests the newest one that is at least a day old and has a Windows CPU build; if none of the listed releases is a day old yet, it suggests the newest one that has a Windows CPU build and says so; the list shows the most recent releases) and tick every kind of computer the stick should work on: Windows, Linux or macOS, with CPU, Vulkan or CUDA. On the pack the launcher is `llm-run.exe` for Windows, `llm-run` for Linux and `llm-run-macos` for macOS, so one stick can hold all three systems. Windows can hold both kinds of PC in one pack: tick "Windows, Intel or AMD PC" and "Windows on ARM, ARM PC, such as Snapdragon". The x64 runtimes go in `bin/windows/<backend>` and the ARM ones in `bin/windows-arm64/<backend>`, and one `llm-run.exe` (the x64 program) serves both: on an ARM PC Windows runs it under emulation and it starts the ARM runtime on its own. The ARM runtime has not been tested on a real ARM PC. A pack with only x64 runtimes should still work on an ARM PC, under emulation and more slowly (neither the emulation nor the detection of the ARM processor has been tried on a real ARM PC); `llm-run` says so when it starts, and `llm-run --arch amd64` or `--arch arm64` chooses a runtime by hand. Linux can hold both kinds of PC too ("Linux, Intel or AMD PC" and "Linux on ARM, ARM PC"): the runtimes go in `bin/linux/<backend>` and `bin/linux-arm64/<backend>`. Linux does not run x64 programs on an ARM PC, so the pack gets one llm-run program per processor (`llm-run-linux-amd64` and `llm-run-linux-arm64`) and `llm-run` becomes a small script that starts the right one; start it with `sh llm-run`. The ARM program has not been tested on a real ARM PC. macOS works like Linux: "Mac with an Intel chip" and "Mac with an Apple chip (M1 or newer)" can share a pack, with runtimes in `bin/macos/<backend>` and `bin/macos-arm64/<backend>`, programs `llm-run-macos-amd64` and `llm-run-macos-arm64`, and `llm-run-macos` as the script that picks one (start it with `sh llm-run-macos`). It does not need Rosetta. Neither Mac version has been tried on a real Mac. There is one CPU choice per kind of computer (system and processor type); tick the one of each kind you will use. It is the slowest backend but needs no special hardware. The wizard uses the checksum that GitHub publishes for each file to check the download, and tells you when a file has none. The Visual C++ option is ticked by default and does what `llm-pack add-vcruntime` does for the Windows runtimes (tried once in a virtual machine; the files stay under Microsoft's terms).
3. **Models.** Paste a Hugging Face link or write `owner/name`, press Inspect, and choose one of the GGUF files that are listed. A model split into several files is refused. A gated model needs the `HF_TOKEN` environment variable (see below). Or type the path of a `.gguf` file on your PC, which is copied to the stick; the wizard refuses a link to a file and a file that does not start with the GGUF signature. If you are unsure which file to tick, `Q4_K_M` is a good first choice.
4. **Build.** The page shows what will happen, how much will be downloaded, how much space is needed (with a 5 percent margin), warnings, and the licenses to read. Nothing is written until you press **Build the USB stick**. You can follow each step and the log, and cancel. Cancel also stops the copy of a model and the unpacking of a runtime. A new build in the same folder removes old temporary files that a killed run left behind.

A build downloads every runtime and model, checks each download, adds it to the pack, copies the `llm-run` program next to `pack.json` for every system you chose (see below), and then checks the finished pack the way `llm-pack verify` does. Each model is hashed again at the end, so a build of a big model takes a while.

If a build fails or you cancel it, everything that was finished stays in the pack, and a half-downloaded model is kept in `data\tmp` inside the pack. Start the wizard again, make the same choices, tick "Add to the pack already in this folder" (under Advanced) if you restarted the wizard, and the build carries on: finished runtimes are skipped and the model download resumes where it stopped. When a build succeeds, `data\tmp` is removed.

### What it never does

- It formats a drive only when you press "Format a drive..." in step 1, and only on Windows. It offers removable drives only (never the drive that holds Windows or a fixed disk; a removable drive that holds the wizard itself or the folder it was started in is listed but refused when you press the button), asks you to type the drive letter, and erases everything on that drive. Windows asks for administrator permission for this one command; if you decline, nothing is formatted. It never changes a partition table or touches any other drive. If the stick is FAT32 and you do not format it, the wizard only warns you.
- It needs an internet connection to build: it asks `api.github.com` for the llama.cpp releases, downloads the runtimes from GitHub, may read a license text from `raw.githubusercontent.com`, and downloads models from `huggingface.co`. It contacts nothing else on purpose, but GitHub and Hugging Face may send a download on to their own download servers.
- It writes only inside the `pack` folder it creates in the folder you chose. It reads, but does not change, the `.gguf` files you add from your PC and the Visual C++ files in the Windows system folder.
- It does not touch a folder named `pack` that holds something else, and it does not add to a pack that it did not create unless you tick the box above.
- It does not remove or edit models or runtimes that are already in a pack.

### The key and the local server

The page is served by `llm-wizard` itself, on `127.0.0.1`, which only your own PC can reach. Because the wizard downloads and writes files, it protects itself more than a plain web page would:

- Every request must name the wizard's own address in its `Host` header, and a request that carries an `Origin` header must come from the wizard's own page, so another web page open in your browser cannot use it.
- Every call to the API must carry a random session key that never appears in the console or in the arguments of the program that opens your browser. The address the wizard prints ends in `#k=` and a one-time code. The browser never sends that part to the server; the page trades the code once for the session key and then the code is useless. The window in which someone who could read the console or the process list could use the address is the time between the wizard starting and your browser loading the page; if the page says the address does not work, stop the wizard and start it again. The key is gone when the wizard stops.
- The page accepts only strict JSON of at most 64 KiB, and it is served with a strict Content-Security-Policy (it loads nothing from the internet and runs no inline code).

The Hugging Face token is only ever read from the `HF_TOKEN` environment variable, as in `llm-pack add-hf`. It is never typed into the page, never shown, never logged and never written to a file; the page only learns whether a token is set. To use a gated model, accept its terms on the model page, set `HF_TOKEN` in the terminal, and start `llm-wizard` from that terminal. See [security-and-antivirus.md](security-and-antivirus.md) for the wider picture.

### Where it looks for llm-run

The pack needs the `llm-run` program next to `pack.json`. For the system the wizard runs on, it looks next to itself. For every system it looks in the sibling folder `..\<os>-<arch>` of its own folder, which is how `scripts\build.ps1` lays out `dist\` (`dist\windows-amd64\llm-wizard.exe` finds `dist\linux-amd64\llm-run`). On the pack the macOS launcher is written as `llm-run-macos` (found as `llm-run` in `dist\darwin-*`), so it does not clash with the Linux `llm-run`. Step 2 and the plan say which programs were not found; the build then still works but leaves them out, and you copy the program next to `pack.json` by hand. Keep the programs in the folders `scripts\build.ps1` creates.

### Limits

- One build at a time.
- At most 12 runtimes and 16 models in one build.
- Only single-file GGUF models, from Hugging Face or from your PC. No conversion and no quantization.
- Windows is the system tested most. Packs for Linux and macOS are built the same way, and were tried only as described in "Linux and macOS" below.
- The wizard runs the same code as `llm-pack` to add things, so the pack it makes is the same kind of folder, and `llm-pack verify` can check it.

### For tests only

`--github-api <url>`, `--hf-base <url>` and `--raw-base <url>` point the wizard at other servers instead of GitHub, Hugging Face and the llama.cpp license host. They exist for the automated tests and accept only plain `http://` addresses on this computer (`127.0.0.1` or `localhost`), so that no token can be sent to another machine. You do not need them.

## Create the pack

Every command below has the same shape: `llm-pack <command> <packdir> [flags]`. `<packdir>` is the folder that becomes the pack. The flags and the folder can come in any order. In the examples, the stick is drive `E:` and the pack folder is `E:\pack`. Run the commands from the folder that holds `llm-pack.exe`, or give its full path. In PowerShell a program in the current folder must be started with `.\`, so where the examples below say `llm-pack`, type `.\llm-pack.exe` (for example `.\llm-pack.exe init E:\pack`). Without the `.\` PowerShell says "The term 'llm-pack' is not recognized". The same goes for `llm-run`: type `.\llm-run.exe`.

Download progress and copy progress are printed as plain lines such as `copying model.gguf: 120.0 MiB of 400.0 MiB (30%)`. Press Ctrl+C once to stop cleanly. Press it a second time to quit at once.

If a command fails, it prints `error: ...` and exits with code 1. If you mistype a command or a flag, it prints the usage text and exits with code 2. `llm-pack help` prints the usage text.

### 1. init: create an empty pack

```
llm-pack init E:\pack
```

This creates `E:\pack` with the folders `models`, `licenses` and `bin`, and an empty `pack.json`. It is safe to run again: an existing `pack.json` is never overwritten.

`init` has no flags.

### 2. add-model: put a .gguf file you already have into the pack

```
llm-pack add-model E:\pack --file C:\downloads\Qwen3-0.6B-Q4_K_M.gguf --license C:\downloads\LICENSE.txt
```

Flags:

| Flag | Needed? | Meaning |
|---|---|---|
| `--file <path>` | yes | The `.gguf` file to copy into the pack. Other file types are refused. |
| `--id <name>` | no | The short name of the model inside the pack. You will type it later with `llm-run --model`. If you leave it out, it is made from the file name: lowercase, without `.gguf`, with odd characters turned into `-`. The file above becomes `qwen3-0.6b-q4_k_m`. An id must start with a letter or digit and may then use letters, digits, `.`, `_` and `-`. |
| `--license <path>` | no, but please use it | A text file with the model's license. It is copied into `licenses\` as `<id>-<file name>`. Without it the command works but prints a warning, because a pack that you hand to someone should carry the license. |

The copy goes through a temporary `.part` file. The tool then reads the copy back and checks its size and its SHA-256 (a fingerprint of the file: if one byte differs, the fingerprint differs) before it moves the file into place and records it in `pack.json`. If anything fails, the files it created are removed.

### 3. add-hf: download a model from Hugging Face

```
llm-pack add-hf E:\pack --repo unsloth/Qwen3-0.6B-GGUF --file Qwen3-0.6B-Q4_K_M.gguf
```

Flags:

| Flag | Needed? | Meaning |
|---|---|---|
| `--repo user/repo` | yes | The Hugging Face repository. |
| `--file <name>` | yes | The `.gguf` file inside that repository. |
| `--revision <name>` | no | A branch, tag or commit of the repository. Default: `main`. |
| `--id <name>` | no | The model id inside the pack. Same rules and same default as in `add-model`. |
| `--sha256 <hex>` | no | The SHA-256 you expect the downloaded file to have, as 64 hexadecimal characters. If it does not match, the download is refused. |

There is no `--license` flag here. The command looks for a file called `LICENSE`, `LICENSE.md` or `LICENSE.txt` at the top of the repository and stores it if it finds one. If the repository has none, the model is added without a license file and the command warns you. That is the normal case: real model repositories on Hugging Face usually have no such file at their top level. Open the model card on the Hugging Face website and add the license by hand before you give the pack to anyone.

Most public repositories need no token. Some models are "gated": you must accept their terms on the Hugging Face website while logged in, and then downloads need your **access token**, a secret string from your Hugging Face account settings. The tool reads it only from the environment variable `HF_TOKEN`. There is deliberately no flag for it, so the token never ends up in your command history. In PowerShell:

```
$env:HF_TOKEN = "paste-your-token-here"
llm-pack add-hf E:\pack --repo some-user/some-gated-repo --file model.gguf
```

In the old Command Prompt (cmd) use `set HF_TOKEN=paste-your-token-here`. Either way the variable only lasts until you close that window. The token is sent only to the Hugging Face address, and is dropped if a download is redirected to another host. It is removed from the environment that `llm-run` gives to `llama-server`.

If the download is interrupted (Ctrl+C, a network drop), run the exact same command again. The partial file is kept in a work folder `data\tmp\hf-...` inside the pack, and the download resumes from there. Delete that folder if you want to throw the partial download away. When the download is complete, the file is moved into `models\` (not copied), and the work folder is removed. The tool records where the model came from in `pack.json` (for example `hf:unsloth/Qwen3-0.6B-GGUF/Qwen3-0.6B-Q4_K_M.gguf`).

### 4. add-runtime: put llama.cpp into the pack

Pick the archive for the backend you want, from the llama.cpp releases page. The easiest way is to let `llm-pack` download it, with the address of the file on that page. A CPU build for Windows x64:

```
llm-pack add-runtime E:\pack --url https://github.com/ggml-org/llama.cpp/releases/download/b12842/llama-b12842-bin-win-cpu-x64.zip --backend cpu --version b12842
```

The official Windows zip has no LICENSE file inside. When the address is an official llama.cpp release (it starts with `https://github.com/ggml-org/llama.cpp/releases/download/<tag>/`), `llm-pack` downloads the LICENSE of the same release tag from the llama.cpp repository, says so on screen, and uses it. For any other address, or when you give a file you downloaded yourself, you must pass the license with `--license`. Copy the text of the `LICENSE` file from <https://github.com/ggml-org/llama.cpp> into a file first:

```
llm-pack add-runtime E:\pack --archive C:\downloads\llama-cpu-windows-x64.zip --license C:\downloads\llama.cpp-LICENSE.txt --backend cpu --version b12842
```

(The archive name, the address and the version here are examples only. Use the real file name or address and the real release tag, which looks like `b` followed by a number. `--zip` still works as another name of `--archive`.)

A CUDA build also needs the CUDA DLL zip next to it:

```
llm-pack add-runtime E:\pack --archive C:\downloads\llama-cuda-windows-x64.zip --extra-archive C:\downloads\cudart-windows-x64.zip --license C:\downloads\llama.cpp-LICENSE.txt --backend cuda --version b12842
```

Flags:

| Flag | Needed? | Meaning |
|---|---|---|
| `--archive <path>` | one of `--archive` / `--url` | A llama.cpp release archive that you already downloaded: a `.zip` (Windows) or a `.tar.gz` (Linux and macOS). The format is detected from the content of the file, whatever its name. `--zip` is another name for the same flag. |
| `--url <https://...>` | one of `--archive` / `--url` | An address to download the archive from. Use this instead of `--archive`, never both. It must start with `http://` or `https://`. Downloads are limited to 4 GiB, and the tool refuses to follow a redirect from https to plain http. |
| `--backend <name>` | yes | `cpu`, `cuda` or `vulkan`. There is no default. |
| `--os <name>` | no | `windows`, `linux` or `macos`. Default: `windows`. |
| `--arch <name>` | no | `amd64` or `arm64`. Default: `amd64`. On a normal Windows PC, leave it out. |
| `--version <text>` | no | A label for the llama.cpp release, such as `b12842`, shown by `list`. Letters, digits and `.`, `_`, `+`, `-` only, at most 64 characters. It is only a note; the tool does not check it against the archive. |
| `--extra-archive <path>` | no | A second archive to unpack into the same runtime folder, for example the CUDA DLL zip. You can repeat the flag to add more. `--extra-zip` is another name for the same flag. |
| `--license <path>` | only if the archive has no license and `llm-pack` cannot fetch one | A text file with the llama.cpp license. It is used only when the archive does not contain a `LICENSE`, `LICENSE.txt` or `LICENSE.md` file. If there is none in the archive, none was passed, and the address is not an official llama.cpp release (or fetching failed), the command refuses to continue, because a pack that carries llama.cpp must carry its license. You can copy the text from <https://github.com/ggml-org/llama.cpp>. |
| `--sha256 <hex>` | no | The SHA-256 you expect for the main archive (the one given with `--archive` or `--url`). With `--url` it is checked right after the download. The extra archives are not checked this way. |

To get the SHA-256 of a file you already have, in PowerShell: `Get-FileHash C:\downloads\the-file.zip -Algorithm SHA256`.

What the command does: it checks the archives, unpacks them into a work folder inside the pack, looks for `llama-server.exe` (`llama-server` for Linux and macOS; it must be in there, in the top folder or a subfolder), and only then moves the result to `bin\windows\<backend>` and records it in `pack.json`. The program `llama-server` is always made executable. If anything goes wrong, the pack is left as it was. For safety it refuses archives that contain odd file names, hard links, device files, more than 5000 entries, or more than 2 GiB of unpacked data in total across all the archives given in one command. A zip with a symbolic link is refused. A symbolic link inside a `.tar.gz` (shared libraries with version numbers often come as links, for example `libllama.so` pointing to a versioned file) is not refused: it is written as a plain copy of the file it points to, because an exFAT stick cannot store links. A link that points outside the archive, to a folder, or in a loop is refused.

A pack can hold one runtime for each combination of system and backend (the x64 and the ARM runtime of the same pair sit in different folders, so both fit; see "Replace a runtime with a newer llama.cpp"). Adding the same combination again replaces the old one (see "Updating or removing a model or runtime").

### 5. add-vcruntime: add the Visual C++ runtime (Windows packs)

```
llm-pack add-vcruntime E:\pack
```

The official llama.cpp programs for Windows are built with Microsoft's Visual C++ tools and need three of its runtime libraries for x64: `vcruntime140.dll`, `vcruntime140_1.dll` and `msvcp140.dll`. An arm64 runtime needs two of them (see below). A PC that has the "Microsoft Visual C++ Redistributable" installed has them. A clean PC may not, and the program then fails to start (seen once in a clean virtual machine, see below). `add-vcruntime` copies these files (two for arm64) from the PC that builds the pack into the runtime folder, right next to `llama-server.exe`. Run `add-runtime` for Windows first: the command stops with a message if the pack has no Windows runtime for the backend.

Flags:

| Flag | Needed? | Meaning |
|---|---|---|
| `--backend <name>` | no | The runtime to add the files to: `cpu`, `cuda` or `vulkan`. Default: `cpu`. Run the command once per backend you added. |
| `--arch <name>` | no | `amd64` or `arm64`. Default: `amd64`. |
| `--from <folder>` | no | A folder that holds the DLLs (three for x64; for arm64 only `vcruntime140.dll` and `msvcp140.dll`). Default: the `System32` folder of this PC's Windows (found through the `SystemRoot` setting). Use it when this PC does not have the files, or to take them from a folder you trust. |

The command checks that each file is there, is a regular file, has a plausible size (between 10 KiB and 8 MiB) and starts with the `MZ` marker of Windows programs. It does not check a digital signature. The files must also match the processor type of the runtime: `add-vcruntime` copies only the files of the `--arch` type, and refuses when the source files are of another type. For **x64** it copies the three files. For **arm64** it copies only `vcruntime140.dll` and `msvcp140.dll`: in the measured build (llama.cpp b13046 win-cpu-arm64, on a Windows 11 ARM64 CI runner) the arm64 llama.cpp programs did not use `vcruntime140_1.dll`, and the System32 files of an x64 PC are x64 files. So from an x64 PC, `add-vcruntime --arch arm64` refuses to copy them; give `--from <folder>` with the arm64 `vcruntime140.dll` and `msvcp140.dll` instead. Then it prints the folder it used, which files it copied and which were already there with the same content, and writes `licenses\vcruntime-NOTICE.txt` into the pack. If a step fails, it removes the files it created and puts back the ones it replaced. Running it again is safe. `pack.json` does not change, and `llm-pack verify` does not look at these files.

These files belong to Microsoft and stay under Microsoft's own license terms, which are not the license of this project. They are copied from the PC that builds the pack, and whoever shares the pack is responsible for checking that Microsoft's terms let them do so. See [models-and-licenses.md](models-and-licenses.md).

Tested once in a virtual machine (a clean Windows 11 25H2 guest): without the DLLs `llama-server` did not start; with `add-vcruntime` the pack started, answered through the API and left no processes behind. Not yet tested on a physical PC.

### 6. list: see what is in the pack

```
llm-pack list E:\pack
```

It prints the models (id, size, a short form of the SHA-256, the file) and the runtimes (system, architecture and backend, version, folder). It warns about a model that has no license file, or whose license file is missing. `list` does not read the big model files, so it is quick.

### 7. verify: check the pack is intact

```
llm-pack verify E:\pack
```

For every model it checks that the file exists, that its size matches `pack.json`, and that its SHA-256 still matches. That means reading the whole file, so a big model on a slow stick takes a while, and it shows progress. For every runtime it checks that the folder exists and contains `llama-server.exe` (`llama-server` on Linux and macOS). It also checks that each license file listed in `pack.json` exists.

When all is well it prints `OK: 1 model(s) and 1 runtime(s) verified in E:\pack` and exits with code 0. Otherwise it prints `verify FAILED` and each problem, and exits with code 1. Run it after you copy a pack to a new stick, and any time you suspect a copy went wrong.

`verify` does not start the model. It only checks that the files are there and unchanged.

### What the pack looks like at the end

```
E:\pack\
  pack.json                   the list of models and runtimes
  models\                     the .gguf files
  licenses\                   license texts of the models and of llama.cpp, and the notice about the Microsoft DLLs
  bin\windows\cpu\            llama-server.exe and its helper files, plus the Visual C++ DLLs (one folder per backend)
  llm-run.exe                 you put this here yourself, see the next section
  data\                       created when you run: logs and caches
```

## Run it

### Put the launcher in the pack

`llm-run` looks for `pack.json` in the folder where `llm-run.exe` itself sits. So copy `llm-run.exe` from `dist\windows-amd64` into the pack folder, next to `pack.json`:

```
copy dist\windows-amd64\llm-run.exe E:\pack\
```

Now the pack folder is complete. You can unplug the stick and plug it into another Windows PC. Note that the stick must not be write-protected, because `llm-run` writes its logs and caches into `data\` inside the pack.

If you would rather keep `llm-run.exe` somewhere else, give the pack's location with `--pack <folder>`.

### Double click or command line

You can double-click `llm-run.exe` in File Explorer. A black console window opens and your web browser opens the selector page. If anything is wrong, the console window may close before you can read the message. In that case open PowerShell, go to the pack folder and start it from there. You will see the messages:

```
cd E:\pack
.\llm-run.exe
```

### A start file on the stick

On Windows you can put a small `.cmd` file in the root of the stick, next to the `pack` folder, so that one double click starts the launcher. Tested: a `.cmd` file in the root that starts `pack\llm-run.exe` works, also when the path has spaces in it. Example, saved as `start.cmd`:

```
@echo off
"%~dp0pack\llm-run.exe" %*
```

`%~dp0` is the folder that holds the `.cmd` file, so the file works whatever drive letter the stick gets. Options typed after the file name are passed on, for example `start.cmd --list`.

### Options

| Option | Meaning |
|---|---|
| `--pack <dir>` | The pack folder. Default: the folder that holds `llm-run.exe`. |
| `--list` | Print the pack's models, the backends it has for this PC, what the tool found about this PC (memory, graphics cards) and which backend it recommends. Then exit. It cannot be combined with `--model`, `--backend`, `--port`, `--ctx`, `--threads` or `--gpu-layers`. |
| `--model <id>` | Start this model directly, without the selector page. |
| `--backend <name>` | Start directly with this backend (`cuda`, `vulkan` or `cpu`). It must be one the pack has for this PC. |
| `--port <n>` | The port to use for the model server, from 1024 to 65535. It needs `--model` or `--backend`. |
| `--ctx <n>` | The context size in tokens: how much text the model can keep in view at once. Default: 8192. The smallest value accepted is 256. A bigger value needs more memory (see "Memory and the context size" below). It works in direct mode and with the selector page. |
| `--threads <n>` | CPU threads for generation, 1 to 1024. Needs `--model` or `--backend`; the selector page has the same setting under Advanced. Default: chosen by the model server. If a model answers very slowly on the CPU, try the number of physical cores. |
| `--gpu-layers <n>` | Model layers to place on the graphics card, 0 to 1000 (0 means none). Needs `--model` or `--backend`. Overrides the automatic choice; ignored by the `cpu` backend. |
| `--no-browser` | Do not open a browser window. The tool prints the address instead. |
| `--system-browser` | Open your default browser. This is the default; the chat list stays on that PC. |
| `--stick-browser` | Keep the chat list on the stick: open Chrome, Brave or Chromium (never Edge) with a profile inside the pack (`data/browser`). The chats are stored there unencrypted; do not sign in to any account in that window. A profile that already shows an account or sync is not used. If no such browser is found, the default browser is used. |
| `--skills` | Let the model read files with llama-server's read-only tools (`read_file`, `file_glob_search`, `grep_search`). Off by default. They can read any file your user can read, not only the pack; use it only with models you trust. Put instructions for the model in the pack's `skills/` folder. The selector page has the same switch as a "Files" box (off until you tick it). While the tools are on, every new chat in the chat window starts with a short system message of behavior rules: when a tool call is denied the model must not try again, must not guess why and must ask what you want instead (in a test, Nemotron 3 Nano 4B retried the tool 2 times out of 2 without the rules and stopped 2 times out of 2 with them; a small sample, one model). Programs that call the server directly do not get these rules. |
| `--help` | Print the list of options. |

A **port** is a number that tells your PC which program a network connection is for. The model server listens on one port, and your browser connects to it. If you do not choose, `llm-run` uses port 18420 when it is free (the browser keeps the chat list per port, so a fixed port keeps your chats), and another free port when it is not; it prints a notice then.

The pack has two folders for you: `skills/` (Markdown files with instructions the model can read; use `--skills` so it can open them) and `mods/` (reserved for a future version; nothing in it is run). Each has a `README.md`. A pack made before this change works without them.

### Memory and the context size

`llm-run` does not leave the memory settings of `llama-server` at their own defaults. It starts the server with a context of 8192 tokens (`-c 8192`) and one slot (`-np 1`, one conversation at a time), and it names the model with its pack id (`--alias`). Without such limits `llama-server` sizes its memory from the model, which can be a lot even for a small model. In one measurement on one Windows PC, a 0.4 GB model used 5.1 GB of RAM with `llama-server`'s own defaults and 1.6 GB with the defaults of `llm-run`.

Real-world numbers, from a single try on 2026-11-29 on one Windows PC with the CPU backend and llama.cpp release b12842 (examples, not guarantees; your speed depends on your processor and memory):

| Model (Q4_K_M) | File size | Generation speed | RAM used |
|---|---|---|---|
| Qwen3-0.6B | about 0.4 GB | about 106 tokens/s | about 1.6 GB |
| Nemotron 3 Nano 4B | 2.7 GiB | about 25.6 tokens/s | about 3.2 GB |
| Nemotron Nano 9B v2 | 6.1 GiB | about 9.2 tokens/s | about 7.2 GB |

All three started in about 5 seconds with a warm disk cache (the files had been read recently, so the drive was not the slow part) and answered through the API. A first start from a slow stick takes longer.

To give the model more room, or to save memory, pass `--ctx`, for example `llm-run --pack E:\pack --model qwen3-0.6b-q4_k_m --ctx 4096`. If a model does not start, a smaller `--ctx` is one of the first things to try.

### Try `--list` first

```
llm-run --pack E:\pack --list
```

This shows what the pack contains and what `llm-run` would choose on this PC, without starting anything. It is a good check on a new PC.

### The selector page

Run `llm-run` with no `--model` and no `--backend`. It starts a small web page that only your own PC can reach (the address starts with `http://127.0.0.1:`), and opens it in your browser. The console shows the address, so you can open it yourself, which is what you do if you used `--no-browser`.

On the page you choose three things and press Start:

- **Model**: the models in the pack, with their file sizes.
- **Backend**: the backends the pack has for this PC. The page pre-selects the one the tool recommends and says why. The recommendation works like this: if an NVIDIA graphics card is found and the pack has a `cuda` runtime, it recommends `cuda`. Otherwise, if a Vulkan-capable setup or any graphics card is found and the pack has a `vulkan` runtime, it recommends `vulkan`. Otherwise it recommends `cpu`. You can pick another one.
- **Port**: leave it empty for any free port, or type a number from 1024 to 65535. Empty means port 18420 if free, otherwise any free port.

The page also lists what it found about the PC: system, memory, graphics cards, whether NVIDIA's driver tool is present, and whether Vulkan is present. NVIDIA cards are listed with their memory, through the driver tool `nvidia-smi`. On Windows, `llm-run` also asks the system for the other display adapters (AMD, Intel) and lists them by name, with the memory size shown as not known; virtual and generic adapters are left out. On Linux and macOS only NVIDIA cards are listed, so for an AMD or Intel card the page shows "None found". That line does not mean the card cannot be used: the tool also relies on whether the Vulkan library file is present on the PC. A separate point: if the pack holds only a CPU runtime, the page says the model will run on the CPU even when a card was found; add a Vulkan or CUDA runtime with `llm-pack add-runtime` to use it.

When you press Start, `llm-run` starts `llama-server`, waits until the model has loaded (up to 5 minutes on the selector page), and then the page sends you to the chat. Loading can take from seconds to minutes, depending on the model size and how fast the stick is. Keep the page open until it moves on.

The page asks `llm-run` about every 2 seconds. If it gets no answer twice in a row (for example because you closed the terminal window, or `llm-run` stopped because the stick was pulled), it says "llm-run is no longer running..." and disables Start, Stop and Open chat. Start `llm-run` again to use the pack.

A note about graphics cards: with `cuda` or `vulkan`, the tool asks `llama-server` to put the whole model on the graphics card only if it is sure the model fits in the card's memory (it counts the file size plus 20 percent). If it cannot measure the memory, or the model does not fit, it sends no layer count: `llama-server` still starts with the graphics-card backend you chose and decides for itself how much of the model to place on the card (what it does then depends on its version and has not been checked). Splitting a model between the card and the processor is not supported yet.

You can run only one model per `llm-run` session. To switch models, stop `llm-run` (Ctrl+C) and start it again.

### Direct mode

Give `--model` or `--backend` and the selector page is skipped:

```
llm-run --pack E:\pack --model qwen3-0.6b-q4_k_m
llm-run --pack E:\pack --model qwen3-0.6b-q4_k_m --backend cpu --port 8080
llm-run --pack E:\pack --backend cpu
llm-run --pack E:\pack --model qwen3-0.6b-q4_k_m --no-browser
```

Rules:

- If the pack holds exactly one model, you can leave `--model` out. If it holds several, you must say which one.
- If you leave `--backend` out, the tool picks the recommended one and prints why.
- A wrong model id or backend gives a message that lists the valid choices.
- The server listens on `127.0.0.1` only. `llm-run` has no option to change that.

When it is ready, it prints:

```
Ready: http://127.0.0.1:8080/
Press Ctrl+C to stop.
```

and opens that address in your browser (unless you used `--no-browser`). That address is `llama-server`'s own chat page: type your question and read the answer. In direct mode the wait for loading is up to 10 minutes, to leave room for a big model on a slow stick.

### Stopping

Press Ctrl+C in the console window. `llm-run` stops `llama-server` and prints `Stopped.`. Prefer this to closing the window with the mouse. On Windows, `llm-run` puts `llama-server.exe` in a job object (a Windows feature that groups processes) that closes when `llm-run` ends, however it ends, and Windows then ends the server too. The end-to-end test checks this by killing the launcher (with a fake server), so a leftover server should not keep the stick busy when you remove it. Closing the console window with the mouse has not been tried by hand. If you ever see a `llama-server.exe` in Task Manager after you thought you were done, end it there. On Linux the kernel is asked to kill the server when `llm-run` ends (the end-to-end test checks it with a fake server). On macOS there is no such protection yet: if `llm-run` is killed, the server may keep running.

**If the stick or the pack folder disappears.** While it runs (in the page mode and in the terminal mode), `llm-run` reads a few bytes of `pack.json` about every 2 seconds. After two failed reads in a row (a read that returns an error) it prints "The USB stick or pack folder is no longer readable...", stops `llama-server` and exits with code 1. A read that does not answer is taken as the stick being gone only after about 15 seconds without any answer, so a slow, busy stick does not stop a healthy model. On Linux, `llm-run` also keeps its own program file in memory at start (best effort). Before that change, a stick simulated by a loop device switched to error through device-mapper made it die with a bus error and no message. With it, the same test passed in the page mode (idle and while the model loads) and in the terminal mode (idle): a clear message, no `llama-server` left and the stick unmounted correctly. The terminal mode while the model loads was not tested. Only on Linux (amd64 and arm64) does the check drop the cached pages of `pack.json` before it reads. On macOS and other Linux processor types the read may be served from the system cache, so detection may not fire when the stick is pulled, and pulling the stick has not been tried there. On Windows it was tested the same way, with a simulated removal in a virtual machine (the stick forced off with a dismount): in every test `llama-server.exe` was gone within 0.2 to 11 seconds. Usually `llm-run` printed the message above and exited with code 1; in some tests Windows itself ended `llm-run.exe` first (exit code 0xC0000006, because the program runs from the removed stick) and no message was shown. Stop the model with Ctrl+C before you remove the stick.

If `llama-server` stops by itself, `llm-run` tells you. In direct mode the message also shows where the log is. If you started from the selector page, the message does not name the log: read `data\logs\llama-server.log` (see below).

### Where things are written

While the model runs, `llm-run` points the temporary folder, the home folder and the caches of `llama-server` at a `data\` folder inside the pack. The log is `data\logs\llama-server.log`. This keeps the host PC clean. Your web browser still keeps its own normal history of the pages it opened. If something does not start, the last lines of that log are the first thing to read.

At start, `llm-run` checks that the model you start exists and has the size recorded in `pack.json`. It does not re-read the whole file (that is what `llm-pack verify` is for, and `verify` checks every model in the pack).

## Use the API from other programs

An **API** is a way for one program to talk to another. When the model runs, `llama-server` also answers requests in the same format as OpenAI's chat service, so many tools and libraries that speak that format can use your local model instead. The model server's address is the one printed after `Ready:`, for example `http://127.0.0.1:8080`. The endpoints (addresses) used below are `/v1/models` (which model is loaded) and `/v1/chat/completions` (send messages, get an answer).

Note: the project's automatic tests check the launch and the first of these endpoints against a fake server only. In the one real test on 2026-11-29 (one Windows PC, CPU backend, three models), the models answered through the API. The calls below follow llama.cpp's documented API.

Start the model on a fixed port so the address does not change:

```
llm-run --pack E:\pack --model qwen3-0.6b-q4_k_m --port 8080
```

### curl

`curl.exe` comes with current Windows. In PowerShell, type `curl.exe` and not `curl`, because plain `curl` in Windows PowerShell 5.1 is a different command.

Check which model is loaded:

```
curl.exe http://127.0.0.1:8080/v1/models
```

The model is listed under its pack id (for example `qwen3-0.6b-q4_k_m`), not under the path of the file.

Ask a question. Quotes inside JSON are awkward in Windows consoles, so put the request in a file. Create `request.json` with this content:

```
{
  "messages": [
    { "role": "user", "content": "Say hello in five words." }
  ]
}
```

If you use Notepad, choose "All files" in the "Save as type" box when you save, or Windows may name the file `request.json.txt`. Then send it:

```
curl.exe http://127.0.0.1:8080/v1/chat/completions -H "Content-Type: application/json" -d @request.json
```

On Linux or macOS you can write it in one line:

```
curl http://127.0.0.1:8080/v1/chat/completions -H "Content-Type: application/json" -d '{"messages":[{"role":"user","content":"Say hello in five words."}]}'
```

The answer is JSON. The text of the reply is in `choices[0].message.content`. `llama-server` runs the one model you started, so you do not need to name a model in the request; libraries that insist on a model name can use the model id shown by `/v1/models`.

### Python, standard library only

This needs only Python 3 (a separate program, from <https://www.python.org/downloads/>) and no extra packages. Save the code below as `ask.py`, open PowerShell in that folder and run `python ask.py` (on Windows `py ask.py` may work if `python` does not):

```python
import json
import urllib.request

URL = "http://127.0.0.1:8080/v1/chat/completions"
payload = {"messages": [{"role": "user", "content": "Say hello in five words."}]}

request = urllib.request.Request(
    URL,
    data=json.dumps(payload).encode("utf-8"),
    headers={"Content-Type": "application/json"},
)
with urllib.request.urlopen(request, timeout=300) as response:
    answer = json.load(response)

print(answer["choices"][0]["message"]["content"])
```

The long timeout is on purpose: the first answer can take a while on a slow PC.

### Keep it local: there is no password

The API has **no authentication**: it asks for no key and no password. `llm-run` does not pass an API key to `llama-server`. Anyone who can reach the port can use your model and see your messages.

Today the server listens on `127.0.0.1`, which only your own PC can reach, and `llm-run` has no option to open it to the network. Keep it that way. Do not forward the port in your router, do not publish it through a tunnel, and remember that other people logged in to the same PC can reach it too. The selector page has extra protections against web pages trying to reach it from your browser, but that does not make the model server itself private from other programs on the PC.

## Updating or removing a model or runtime

`llm-pack` can add things. It has **no remove command and no update command**. Here is what works today.

### Replace a runtime with a newer llama.cpp

This is supported directly. Run `add-runtime` again with the same system, architecture and backend:

```
llm-pack add-runtime E:\pack --archive C:\downloads\the-newer-zip.zip --license C:\downloads\llama.cpp-LICENSE.txt --backend cpu --version b13000
```

The old runtime of that combination is replaced. The new one is built in a work folder first and swapped in at the end. If something fails, the old runtime is put back. Close `llm-run` and anything else using the pack first, because Windows will not replace a folder that is in use. For CUDA, pass the `--extra-archive` again. The whole runtime folder is replaced, so the Visual C++ DLLs that `add-vcruntime` put there are gone too: run `add-vcruntime` again for that backend.

The x64 runtime of a system and backend keeps its folder (`bin\windows\cuda`, for example) and the ARM one goes in `bin\windows-arm64\cuda`, so `--arch arm64` next to an existing `amd64` runtime of the same backend adds it without touching the x64 one. Only an old pack that already holds the other architecture in the same folder is refused; use a separate pack for that.

### Replace a model

There is no replace. A new model needs a new id and a new file name. To swap an old model for a new one, add the new one, then remove the old one by hand (next part).

If you want to re-add a model with the same id or the same file name, remove the old one first, otherwise `add-model` and `add-hf` stop with an error that says the id or the file already exists. `add-hf` notices a taken id only after the download has finished. It keeps the finished file in `data\tmp`, and running the same command again with a different `--id` reuses that file instead of downloading it again.

### Remove a model by hand

1. Close `llm-run`.
2. Delete the model file from `models\`.
3. Delete its license file from `licenses\` (it is named `<id>-...`).
4. Open `pack.json` in a text editor and delete that model's entry from the `"models"` list. Keep the file valid JSON: watch the commas between entries. Do not add fields the tool does not know; it rejects unknown fields on purpose.
5. Run `llm-pack verify E:\pack`. If it says `OK`, you did it right.

### Remove a runtime by hand

1. Close `llm-run`.
2. Delete the runtime folder, for example `bin\windows\cuda`.
3. Delete that runtime's entry from the `"runtimes"` list in `pack.json`.
4. Leave `licenses\llama.cpp-LICENSE.txt` in place while any runtime remains, because every runtime entry points to that one file.
5. Run `llm-pack verify E:\pack`.

### If a command stopped half way

Work folders live inside the pack's `data\` folder: `.runtime-add-...` directly in `data\`, and `hf-...` and `.rt-download-...` in `data\tmp\`. They are normally removed when a command finishes (and `data\tmp\` and `data\` too, when the command created them and they are empty again). After a crash or a power cut you may find one. For `hf-...`, keep it if you plan to run the same `add-hf` again (it resumes). Otherwise you can delete it. Nothing in `pack.json` refers to them. Only delete folders inside your own pack.

## Windows on ARM (arm64)

The build script also builds `llm-pack`, `llm-run` and `llm-wizard` for `windows/arm64`, for PCs with an ARM processor. The build script marks that target as untested. It was measured once on a Windows 11 ARM64 CI runner (a GitHub-hosted virtual machine, not a physical ARM PC) on 2026-12-07: llama.cpp release b13046, the `win-cpu-arm64` runtime and the model Qwen3-0.6B. The model started and answered, and `go test ./...` passed. That is one machine, one model and the CPU runtime only.

For an arm64 runtime, give `add-runtime` the arm64 archive and `--arch arm64` (the file name is a placeholder):

```
llm-pack add-runtime E:\pack --archive C:\downloads\llama-bXXXX-bin-win-cpu-arm64.zip --license C:\downloads\llama.cpp-LICENSE.txt --backend cpu --arch arm64 --version bXXXX
```

Then add the Visual C++ files for arm64 (see "5. add-vcruntime"): `vcruntime140.dll` and `msvcp140.dll` only.

## Linux and macOS

**Still untested on a real Linux or macOS machine and on a real stick.** The programs compile for Linux (Intel/AMD and ARM) and macOS (Intel and Apple's ARM chips), and the build script produces them. The automated tests also run on Ubuntu in the CI workflow (a job that is allowed to fail). Before 2026-12-07 no real llama.cpp and no real model had been run on these systems; since then one real model ran on Linux in a virtual machine (see below), and macOS was tried only on a CI runner (below). Treat this section as a plan, not as a promise.

**macOS, GitHub Actions runner (macOS 26.7.2, arm64), not a real Mac and not a real stick.** `go test ./...` passes. A pack on an exFAT disk image was built and verified, `llm-run` started from it and the model answered. Ctrl+C left no `llama-server`; `kill -9` of `llm-run` left one running. The image could not be ejected while `llm-run` was open. `llm-run` and `llama-server` are ad-hoc signed, with no TeamIdentifier, and `spctl` rejects a copy marked as downloaded (indicative only). This run was done when the launcher was still called `llm-run`; on the pack it is now `llm-run-macos`. Not tried: double click, Gatekeeper dialogs, other macOS versions.

**Ubuntu 24.04 with a desktop, simulated USB stick (exFAT), 2026-12-07.** The pack was created with `llm-pack`, checked with `llm-pack verify` and started with `llm-run` from an exFAT image that stood in for the stick. A `.sh` script on the stick does not run with a double click: the file manager opens it as text. Right-click it and choose **Run as a Program**; that works.

A pack can serve several systems. The runtimes live in separate folders, `bin\<system>\<backend>`, and `pack.json` remembers which system and architecture each one is for. `llm-run` looks only at the entries that match the PC it is on.

To add a runtime for another system, download the llama.cpp release archive for that system and architecture from the releases page (a `.tar.gz` for Linux and macOS), and tell `add-runtime` which system it is for. You can also pass the address with `--url` instead of a file, as on Windows:

```
llm-pack add-runtime E:\pack --archive C:\downloads\llama-linux-archive-for-your-cpu.tar.gz --license C:\downloads\llama.cpp-LICENSE.txt --backend cpu --os linux --arch amd64
llm-pack add-runtime E:\pack --archive C:\downloads\llama-macos-archive-for-your-chip.tar.gz --license C:\downloads\llama.cpp-LICENSE.txt --backend cpu --os macos --arch arm64
```

(The file names are placeholders.) The accepted values are `--os windows|linux|macos` and `--arch amd64|arm64`. The archive must contain a file called `llama-server` (on Linux and macOS, with no `.exe`), or the command refuses it. `add-runtime` reads both `.zip` and `.tar.gz` files and detects the format from the content, so you do not need to repack anything. Symbolic links inside a `.tar.gz` are turned into plain copies (an exFAT stick cannot store links), and `llama-server` is always marked executable. The first command runs on any PC, including Windows: the tool only unpacks the archive. It cannot check that the archive really matches the `--os` and `--arch` you typed, so choose the right one. `add-vcruntime` is only for Windows packs.

What `llm-run` knows on these systems:

- On Linux it detects NVIDIA cards through `nvidia-smi` and Vulkan through the Vulkan library files in the usual places.
- On macOS it does not detect a graphics card. The backend names it knows are still only `cpu`, `cuda` and `vulkan`, so a macOS pack can use `--backend cpu`.

To carry one stick between systems, put the matching launcher in the pack folder next to `llm-run.exe`. The macOS launcher gets its own name on the pack, so the three names do not clash:

```
E:\pack\llm-run.exe           from dist\windows-amd64
E:\pack\llm-run               from dist\linux-amd64 (or linux-arm64)
E:\pack\llm-run-macos         from dist\darwin-arm64 (or darwin-amd64), renamed
```

(`llm-wizard` writes these names by itself. The build folders keep the name `llm-run`.)

Then, on Linux or macOS, from a terminal in the pack folder:

```
cd /media/me/stick/pack
chmod +x llm-run        # on macOS: chmod +x llm-run-macos
./llm-run --list        # on macOS: ./llm-run-macos --list
./llm-run               # on macOS: ./llm-run-macos
```

`chmod +x` marks the file as runnable; a file copied from Windows loses that mark. This is a guess, not something tested. `add-runtime` marks `llama-server` as executable when it unpacks it, but the mark may be lost when the pack is copied to a stick or built on Windows, so run `chmod +x` on `llama-server` in `bin/<system>/<backend>` as well, because `llm-run` starts it. exFAT has no execute permission bit at all, so on an exFAT stick `chmod` may have no effect and starting the programs directly from the stick on Linux or macOS may not work (unverified); the permissions come from how the system mounts the stick. If it refuses to run, copy the pack to a folder on a Linux or macOS file system. Some systems also mount USB drives in a way that refuses to run programs from them, and macOS may warn about a program that was not signed by a known developer. Both are possible; neither has been tried. Use exFAT on a stick that moves between Windows, Linux and macOS. On macOS the model server is also not tied to the launcher: if `llm-run-macos` is killed, `llama-server` may keep running (it did, in the runner test above; Windows and Linux have that protection).

If you try this, please tell the maintainers what happened, good or bad. See [CONTRIBUTING.md](../CONTRIBUTING.md).
