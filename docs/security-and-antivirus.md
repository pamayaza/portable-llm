# Security and antivirus

This page explains what portable-llm does on your computer, what it does not protect you from, and why Windows may show a warning when you start it. It is written for people who are not security experts.

Statements about this tool were checked against its source code. Statements about llama.cpp and Windows come from their own documentation and were not checked here. Where something has **not** been tested, the page says so.

A few words you will see:

- **Pack**: one folder that holds a model, the llama.cpp program that runs it, and a file called `pack.json` that lists them. You can copy it to a USB stick.
- **llm-pack**: the program that builds and checks a pack.
- **llm-run**: the program that starts a pack.
- **llm-wizard**: the program that builds a pack for you from a page in your browser.
- **llama-server**: the program from the llama.cpp project that really runs the model. It is not written by this project. llm-run starts it for you.
- **Hash (SHA-256)**: a fingerprint of a file, a long string of letters and digits. If one byte of the file changes, the fingerprint changes completely.
- **Port**: a number after an address, such as the 8080 in `127.0.0.1:8080`. One computer can run many network programs at once, and each one uses its own port.
- **Environment variable**: a named setting that a program reads from the window it was started in, for example `HF_TOKEN`. It lives only in that window.
- **Symbolic link**: a file that is only a pointer to another file or folder somewhere else.
- **Shell history**: the list of commands your terminal window remembers, so you can press the up arrow to repeat one.
- **Loopback address (127.0.0.1)**: an address that means "this computer only". Programs listening on it cannot be reached from other computers.

For the whole picture of how the parts fit together, see [architecture.md](architecture.md). For how to use the tools, see [usage.md](usage.md).

## What this tool does and does not do

**It sends no telemetry.** The code has no usage statistics, no crash reports, no update check and no "phone home". We searched the code for every place where it opens a network connection. These are the only ones:

| When | Where it connects | Why |
|---|---|---|
| You run `llm-pack add-hf` | `https://huggingface.co`, and any other Hugging Face download host it redirects to (large files usually come from a separate host) | To download the model file and its license text. |
| You run `llm-pack add-runtime --url <address>` | The address you typed | To download the llama.cpp archive. |
| You run `llm-pack add-runtime --url <address>` with an official llama.cpp release address and the archive has no license | `https://raw.githubusercontent.com/ggml-org/llama.cpp/` (and any host it redirects to over https) | To download the LICENSE of the same release. Nothing else is fetched this way, and any other address never triggers it. |
| You run `llm-run` | Only `127.0.0.1` (this computer) | To talk to its own selector page and to llama-server. |
| You use `llm-wizard` and press Build (or look at the runtime and model steps) | `https://api.github.com` for the list of llama.cpp releases; the download addresses that list contains (the llama.cpp release files on GitHub, and any host GitHub redirects to); `https://raw.githubusercontent.com/ggml-org/llama.cpp/` for the LICENSE of a release whose archive has none; `https://huggingface.co` and the hosts it redirects to, for the model files, their license and the list of files of a repository | To list releases, download runtimes and models, and read their licenses. It sends no access token to GitHub. |

Apart from those redirects, nothing else in the code reaches the internet. In particular, `llm-run` never downloads anything. If you only copy a model with `add-model`, a runtime with `add-runtime --archive` (with `--license` if the archive has none) and the Visual C++ files with `add-vcruntime`, the packaging step is fully offline too.

Two limits to that claim:

- llama-server is a separate program that we did not write and have not audited. We start it only on the loopback address (below), but we cannot speak for everything it does inside.
- The selector page and llama-server are shown in your browser. We only checked the selector page's own files: they make requests to the same local address and nowhere else.

**The selector page listens only on this computer.** When you run `llm-run` without `--model`, it opens a small web page so you can choose a model, a backend and a port. The page is served on `127.0.0.1`. The code also checks two things on every request, to stop a web page from another site from controlling it:

- The `Host` header must be `127.0.0.1:<port>` or `localhost:<port>` (the port being the selector's own port). The `Host` header is a line every browser adds to a request that says which address it was sent to. A malicious site that tricks your browser into talking to your computer would carry its own name there, and the request is refused.
- If the request has an `Origin` header (the browser's note of which page sent it), it must come from this same page.

The page also sends headers that tell the browser not to embed it in another page and not to load scripts from anywhere else.

**llama-server is started on the loopback address.** `llm-run` passes `--host 127.0.0.1` to it. The model's chat page and its API are therefore reachable only from your own computer. You cannot change this from the `llm-run` flags (see the next section).

**The Hugging Face token is read only from `HF_TOKEN`.** Some Hugging Face models need you to log in. If you have an access token (a password-like string from your Hugging Face account), `llm-pack add-hf` reads it from the `HF_TOKEN` environment variable and from nowhere else. In detail:

- There is no `--token` flag. If you type one by mistake, the program refuses and says to use `HF_TOKEN`; it does not print what you typed.
- The token is sent only to Hugging Face, as an `Authorization` header. If the download is redirected to a different host, the header is removed before following the redirect.
- Error messages are scrubbed: if the token would appear in one, it is replaced by `[redacted]`.
- It is never written to a file. The `pack.json` entry for a downloaded model records only `hf:<repo>/<file>` as its source.
- When llm-run starts llama-server, it removes `HF_TOKEN` and `HUGGING_FACE_HUB_TOKEN` from the environment it passes on. llama-server does not need them.

Your token still sits in your own terminal window while you work. In PowerShell you set it with `$env:HF_TOKEN = "your-token-here"` and remove it with `Remove-Item Env:HF_TOKEN`. Closing the window also removes it.

**Files stay inside the pack.** When llm-run starts llama-server, it points the temporary-file, home, config and cache folders to a `data/` folder inside the pack. The log is `data/logs/llama-server.log`. This keeps the host computer tidy. It is **not** a sandbox: llama-server still runs with your user's rights and could read any file you can read. We have not checked what llama-server writes to its log, so look at `data/` before you hand a pack to someone else, and delete it if you are not sure.

**Other facts about what runs on your machine:**

- The programs have no third-party Go libraries: `go.mod` lists none, so they use only Go's standard library.
- To detect your graphics card, llm-run runs `nvidia-smi` (NVIDIA's own tool) if it exists and, on Windows, asks the system for the names of the display adapters with PowerShell (`Get-CimInstance Win32_VideoController`), and checks whether the Vulkan system library is present. Besides that it only reads your system type and how much memory you have. On Windows and Linux it reads the memory size directly. On macOS it runs the system command `sysctl` to get it.
- `llm-pack add-vcruntime` copies the Microsoft Visual C++ DLLs that the runtime needs (three for x64, two for arm64) from the Windows system folder of the PC that builds the pack (or from a folder you name with `--from`) into the pack, so they should run on the PCs you plug the stick into (tested once in a virtual machine on a clean Windows 11 PC, not yet on a physical PC). It checks their size, that they start with the `MZ` marker of Windows programs, that the PE header is valid and that the processor type of each file matches the runtime; it never copies files of another processor type. It does not check their digital signature, so run it on a PC you trust. The files belong to Microsoft and stay under Microsoft's own license terms; the pack gets a notice about it in `licenses/vcruntime-NOTICE.txt`. Whoever shares the pack must check that Microsoft's terms allow it.
- About every 2 seconds llm-run reads a few bytes of `pack.json` from the pack, to notice when the stick was pulled. It only reads; it writes nothing and contacts nothing. On Linux it also keeps its own program file in memory at start.
- Only when you press "Format a drive..." in the wizard (Windows only), the wizard starts `powershell.exe` (by its full path) with an encoded command that runs `Format-Volume`, and, when the wizard is not already administrator, a second elevated `powershell.exe` through `Start-Process -Verb RunAs`, so Windows shows its own permission prompt. It writes a small log file in your temporary folder only to bring an error message back, and deletes it.
- To open your browser, llm-run starts the system's standard "open this address" command (`rundll32` on Windows, `open` on macOS, `xdg-open` on Linux). The address is passed as an argument, not through a shell.

## The local API has no password

llama-server offers an **API**: a way for other programs to send it text and get answers back. It speaks the same language as the OpenAI API, so many tools can use it. llm-run does not set a password (llama-server has an option for one, `--api-key`, but llm-run neither uses it nor lets you pass it).

What "no password" means in plain words: **any program running on the same computer, and any other user logged in at the same time, can send requests to your model.** They only need to know the port number, and the port is printed in the window.

- The default host is `127.0.0.1`. That address is not reachable from other computers, so nobody on your network or on the internet can connect.
- A user **cannot change the host from the llm-run flags.** The only flags are `--pack`, `--no-browser`, `--list`, `--model`, `--backend`, `--port`, `--ctx`, `--threads` and `--gpu-layers`. The launcher code has a host setting inside, but llm-run never sets it, so it always uses `127.0.0.1`. The tool never opens the API to the network.
- If you wish to open it to your network anyway, you would have to edit the source code or run llama-server yourself. We do not recommend it: without a password, anyone who can reach it can use your model and your computer's power.

On a **shared PC** (a family computer, a lab, a library, a remote desktop server) other people logged in at the same time can reach `127.0.0.1` too. If that worries you, do not run a pack there, or stop it (Ctrl+C) when you are done. When you stop llm-run with Ctrl+C, it stops llama-server too. On Windows, llm-run also binds llama-server to itself with a job object, so the server ends even if llm-run is killed (the end-to-end test checks this with a fake server). On Linux it asks the kernel to kill the server when llm-run ends. On macOS there is no such protection yet: if llm-run is killed abruptly, check that llama-server is not left running.

The selector page's `Host` and `Origin` checks protect that page from other web sites. They do not add a password for a program on your own machine, since such a program can send any header it likes. We did not test how llama-server answers requests that come from web pages open in your browser, so do not assume it is protected against them.

## The wizard is a local server that downloads and writes files

`llm-wizard` serves a page, like the selector, but this page can start downloads and write files on your drive. A web page from another site, or another program on your PC, must not be able to do that for you. This is what protects it, and what it does not cover.

What protects it:

- **It listens on `127.0.0.1` only.** Other computers cannot reach it. The program refuses to start if the listener would be on another address.
- **Host and Origin checks.** As with the selector, every request must name `127.0.0.1:<port>` or `localhost:<port>` in its `Host` header, and a request that carries an `Origin` header must come from the wizard's own page. A site that tricks your browser into talking to your computer fails both.
- **A random key, traded once.** Every call to the wizard's API must carry a random session key made when the wizard starts. The address ends in `#k=` and a one-time code, not that key: the page trades the code once for the key, so the key is never in the console or in the arguments of the program that opens the browser. Browsers never send the part after `#` to a server, and the page removes it from the address bar after reading it. A used code opens nothing. Without the key, the API answers 403.
- **Strict requests.** The API accepts only `application/json` bodies of at most 64 KiB, with no unknown fields.
- **A Content-Security-Policy** that lets the page load scripts, styles, fonts and connections only from the wizard's own address, and headers that forbid embedding it in another page.
- **The server decides what is downloaded.** The page can only choose from releases, runtimes and Hugging Face files that the wizard listed itself, and the download addresses of runtimes come from GitHub's answer, not from the page.
- **It writes only inside `<the folder you chose>\pack`.** It refuses the root of your system drive, network paths, its own program folder and a `pack` folder that holds something else. It does not remove anything that is already in a pack. The one exception to "writes only inside the pack" is the optional "Format a drive..." button of the wizard (Windows only): it erases a removable drive you choose, after you type its drive letter, through Windows' own `Format-Volume` command, and Windows asks for administrator permission for it. The wizard checks again, at that moment, that the drive is removable, is not the drive that holds Windows and does not hold the wizard's own folder or the folder it was started in, and it refuses while a build runs.
- **The Hugging Face token** is read only from `HF_TOKEN`, is never shown on the page (the page only learns whether one is set), and is scrubbed from every message.

What is left to you:

- **Keep the full address private until your browser has opened it.** The one-time code in the address is useless afterwards, but before that anyone who can read the console window or the process list, or who gets the address with `#k=`, could use it first. Do not paste it in a chat or a screenshot. If the page says the address does not work, stop the wizard and start it again. The keys stop working when the wizard stops.
- **Do not run the wizard on a PC you do not trust,** and on a shared PC remember that other users logged in at the same time can reach `127.0.0.1`; the key is what keeps them out, so do not leave the window where they can read it.
- **Check what you download.** The wizard checks each runtime against the SHA-256 that GitHub publishes for it, and tells you when there is none. That proves the file is the one GitHub serves for that release, not that the program is harmless. Models are checked against the hash Hugging Face announces. Read the licenses it lists.
- **Test-only options.** `--github-api`, `--hf-base` and `--raw-base` exist for the automated tests. They accept only plain `http://` addresses on this computer, so they cannot send your token elsewhere, but you do not need them.
- The programs of a stick made by the wizard are not code-signed, like the others (see the next section).

## Why Windows may warn about the programs

The programs built by this project are **not code-signed**. Code signing means a company vouches for a program with a certificate that costs money every year; a program without it shows up as "unknown publisher".

Because of that, you may see:

- **SmartScreen**, the Windows feature that checks downloaded programs, may say "Windows protected your PC" the first time you run a program that few people have run before.
- Your **antivirus** (the built-in Windows Defender or another one) may stop, quarantine or flag a program it has not seen before.

This is common for small tools from independent authors. It does not mean the program is bad, and it does not prove the program is good either. A warning on a harmless file is called a **false positive**: the antivirus guessed wrong. Programs that start other programs, open a local web server and run from a removable drive can look suspicious to such guesses, and that describes llm-run.

**What we saw (2026-12-16):** on the PC where the release candidates were built and run, Windows Defender (real-time protection on, signatures updated that day) raised no alert for the programs: its event log holds no detection (events 1116 and 1117) from 2026-12-12, the day of the first candidate, to that date. That is one PC and one version of Defender. How other antivirus products and SmartScreen react has not been tested, we cannot tell you whether yours will complain, and we will not promise that it will not. If your antivirus flags a file you built yourself from source you trust (next section), you can report it to the antivirus vendor as a false positive. A matching hash alone is not enough to dismiss a detection if the hash list came from an untrusted place. Do not turn your antivirus off, and do not add a blanket exclusion for a whole drive.

The llama.cpp programs inside a pack are also unsigned programs from a third party, copied from an archive. Your antivirus may scan them as well, and the first launch from a USB stick can be slow while it does.

## A Defender rule that blocks programs on USB drives

Some Windows PCs, mostly company PCs, turn on a Microsoft Defender feature called **attack surface reduction (ASR)**. One of its rules is named **Block untrusted and unsigned processes that run from USB**. It stops programs that are not signed and that start from a removable drive. The programs of this project are not signed (see above), so on a PC where this rule is on, they are blocked.

What we measured, in virtual machines, with the same code:

- Without the rule, `llm-run` starts from the stick.
- With the rule on, `llm-run.exe` gets "Access denied", and Defender records event 1121.

If this rule is on your PC, a pack will not start from the stick there. Ask your IT department for an exception for `llm-run.exe`, and for any other program of the pack that is blocked (`llama-server.exe` may be blocked too; we did not check it). Give them this page and event 1121. Do not turn off Defender or change this rule yourself. This was measured only in virtual machines, not on a physical PC.

## How to verify what you downloaded or built

The build script `scripts\build.ps1` builds the three programs for every supported system into a `dist\` folder and writes `dist\SHA256SUMS`. That is a plain text file with one line per program: the hash, two spaces, and the path inside `dist\`. For example:

```
3f2a...64 hex characters...  windows-amd64/llm-run.exe
```

The build strips debug information and does not embed your folder names in the programs. The Windows build is the most tested one. The Linux build ran one real model in a virtual machine. The macOS build was run on a GitHub Actions runner (macOS 26.7.2, arm64), not on a real Mac. On that runner `llm-run` and `llama-server` were ad-hoc signed, with no TeamIdentifier (there is no developer identity behind them), and `spctl` (the macOS check for downloaded programs) rejected a copy marked as downloaded; this is indicative only. Double click, Gatekeeper dialogs and other macOS versions were not tried. That run was done when the macOS launcher was still called `llm-run`; on the pack it is now `llm-run-macos`.

The Windows programs end up in `dist\windows-amd64\`. The copy of `llm-run.exe` that you put next to `pack.json` is the same file. Pick the `SHA256SUMS` line whose path ends in the file name you are checking (`llm-run.exe` or `llm-pack.exe`). The list comes from the `dist\` folder you built yourself, or from a separate place you trust if someone else built the programs.

To check a file with PowerShell, calculate its hash and compare it with that line:

```powershell
cd dist\windows-amd64
Get-FileHash .\llm-run.exe -Algorithm SHA256
```

`Get-FileHash` prints the hash in capital letters; `SHA256SUMS` uses small letters. They are the same if the letters match when you ignore the case. To let PowerShell compare for you:

```powershell
$expected = "paste the hash from SHA256SUMS here"
$actual = (Get-FileHash .\llm-run.exe -Algorithm SHA256).Hash
if ($actual -eq $expected) { "MATCH" } else { "DIFFERENT - do not run it" }
```

PowerShell's `-eq` ignores letter case for text, so this works with either spelling.

What a matching hash tells you: the file is exactly the file the person who wrote the hash had. It does **not** tell you the file is safe. If an attacker changed both the program and the hash list in the same place, they will match. So:

- Get the hash from a place that is different from where you got the file, and that you trust.
- If you do not trust a downloaded binary at all, **build from source**. Install the Go toolchain (version 1.27.4 or newer, from https://go.dev/dl/), read the code if you wish, open PowerShell in the repository folder and run `powershell -NoProfile -File scripts\build.ps1`. The programs appear in `dist\windows-amd64\`. Then the program is one you made yourself. The code uses no outside libraries, so the amount of code to trust is just this repository plus Go itself.

## Verifying a pack

`llm-pack verify <packdir>` checks a pack and exits with a non-zero code if anything is wrong. For example, from the folder that holds the programs: `.\llm-pack.exe verify E:\pack`. For each model in `pack.json`, it checks:

- the file exists and is a regular file;
- its size matches the size recorded in `pack.json`;
- its SHA-256 matches the hash recorded in `pack.json` (it reads the whole file, so a big model takes a while on a slow stick);
- the license file listed for it exists.

For each runtime (llama.cpp build), it checks that the folder exists, that `llama-server` (`llama-server.exe` on Windows) is in it, and that the license file listed for it exists. It also refuses a `pack.json` that is not valid.

This catches the common problems: a copy that was cut short because the stick was full, a file damaged on a worn-out drive, a missing file. Run it after you copy a pack to a stick and before you rely on it.

What it **cannot** guarantee:

- It compares files with `pack.json`, but `pack.json` sits on the same stick. Someone who can write to the stick can change a model **and** its hash in `pack.json`, and `verify` will say OK. It proves the pack is consistent, not that it is trustworthy.
- It does not hash the llama.cpp programs. The manifest stores no hash for runtimes, so `verify` only checks that `llama-server` is there. It does not notice a replaced or modified program, and it does not look for extra files.
- It does not look inside a model. It does not check that a `.gguf` file is a well-formed GGUF file or that it is a model you should trust. (`add-model` only checks that the file name ends in `.gguf` and that the file is not empty.)
- At launch, `llm-run` checks only that the model file exists and has the right size. It does **not** recompute the hash each time, because that is slow for big models. Run `verify` when you want the full check.

## What to do if you find a vulnerability

A vulnerability is a flaw in the tool that could be used to harm someone, for example a way to make a crafted archive (.zip or .tar.gz) write outside the pack folder, or a way to leak the token.

Please do **not** open a public issue for it. Public issues are visible to everyone, including people who would misuse the flaw before it is fixed.

Instead, use **GitHub private vulnerability reporting**: open the repository's Security tab and choose "Report a vulnerability". Only you and the maintainers can see the report. Include what you did, what you expected, what happened, and your system (Windows version, and whether you built the tool yourself). The details and the supported versions are in [SECURITY.md](../SECURITY.md).

Problems in llama.cpp itself (for example, a crash when it reads a model) belong to the llama.cpp project: report them at its own repository, https://github.com/ggml-org/llama.cpp.

## Threat model

A threat model is a list of "what could go wrong" and "what is done about it". This table is short on purpose. The last column is what remains your job.

| Threat | What the code does about it | What is left to you |
|---|---|---|
| **Zip-slip in a runtime archive.** A malicious zip contains a file named like `..\..\evil.exe` or an absolute path, so unpacking it writes outside the pack. | `add-runtime` checks every entry name of a zip before extracting that zip, and extracts only into a temporary folder under `data/`, so nothing reaches the real runtime folder unless every zip passed. It refuses `..`, absolute paths, backslashes, `:` (drive letters and hidden Windows streams), control characters, Windows device names such as `nul`, names that differ only by letter case, and, in a zip, symbolic links. A `.tar.gz` gets the same checks and also refuses hard links, devices and pipes; its symbolic links are not kept as links but written as plain copies of the file they point to (an exFAT stick cannot store links), and a link that points outside the archive, to a folder or in a loop is refused. It checks again that every target is inside the destination. Limits: 2 GiB of unpacked data and 5000 entries in total, and each file must match its declared size (zip-bomb protection). It swaps the temporary folder in only when everything passed, so a failed add leaves the pack as it was. | Use only archives (.zip or .tar.gz) from the real llama.cpp release page, https://github.com/ggml-org/llama.cpp/releases. Example: `.\llm-pack.exe add-runtime E:\pack --archive <file> --license <license file> --backend cpu --sha256 <64 hex characters>`. `--sha256` accepts capital or small letters. We cannot point you to a hash list that we have checked: look at the release page for one, and if you find none, treat the archive as unchecked. These checks stop files from landing in the wrong place; they do not make the programs inside the archive safe (see the last row). |
| **A corrupted download.** The file is cut short or damaged on the way. | `add-hf` downloads to a `.part` file, can resume, and checks the hash against `--sha256` if you give one, or otherwise against the hash Hugging Face announces for the file. On a mismatch the partial file is deleted. `add-model` copies the model, reads the copy back and compares size and hash before registering it. `add-runtime` checks the main archive against `--sha256` if you give one, and downloads over `--url` are capped at 4 GiB. | Pass `--sha256` when you know the right value. If Hugging Face sends no hash and you give none, the download is not checked against anything upstream (the pack still records the hash of what it received). Extra archives given with `--extra-archive` are not hash-checked. `add-runtime --url` accepts plain `http://` addresses (it only refuses to be redirected from https to http), so prefer `https://`. Run `llm-pack verify` after copying a pack to a stick. |
| **Secret leakage.** Your Hugging Face token ends up in a file, a log or a message. | The token comes only from `HF_TOKEN`, has no command-line flag, is sent only to Hugging Face, is removed on cross-host redirects, is scrubbed from error text, and is never written to `pack.json`. Download addresses are shown without the query string and user info, and the runtime address is not stored in the pack. llama-server does not receive the token variables. | Keep the token out of scripts and out of your shell history. For `add-hf`, `--sha256 <64 hex characters>` works the same way. Use a token with the fewest rights you can. Check `data/` before sharing a pack. |
| **A malicious model file.** A `.gguf` file is crafted to exploit a bug in the code that reads it. | The tool does not inspect model contents. It records size and hash so you can tell if a file changed, but a hash cannot say whether a file was safe in the first place. llama-server runs with your user's rights and is not sandboxed. | A GGUF file is read by llama.cpp, and a bug there could in theory be abused by a crafted file. Only use models from sources you trust, keep llama.cpp up to date (add a newer release with `add-runtime`), and read the model's license. Do not run a model you cannot trust on a computer with sensitive data. |
| **A malicious llama.cpp archive.** The archive you give to `add-runtime` contains a harmful `llama-server`. | Only the unpacking checks above. The code cannot tell a real `llama-server` from a fake one: it just looks for a file with that name and, later, runs it. A `--sha256` check protects you only if the hash really comes from the project. | Get the hash from a trusted place, not from the page you took the file from if an attacker could change both. For more safety, build llama.cpp from source yourself, or compare the hash with a second independent source. Hash-check the main archive with `--sha256`; extra archives are not checked. |
| **Wrong or replaced Visual C++ DLLs.** `add-vcruntime` copies DLLs from the PC that builds the pack, and a bad copy there would travel with every pack you build. | It checks that each file exists, is a regular file, is between 10 KiB and 8 MiB and starts with `MZ`. It writes each file through a temporary name, and undoes its changes if a step fails. It does not check a digital signature. It does check the processor type (architecture) of each DLL against `--arch` and copies only the files that match (three for x64, two for arm64, see [usage.md](usage.md)), so use `--from` with arm64 DLLs when you build an arm64 pack. | Build packs on a PC you trust, or use `--from` with a folder you trust. The files are Microsoft's: check that you may share them. |
| **Another site or program drives the wizard.** A web page open in your browser, or a program on your PC, sends requests to the wizard's port to make it download or write files. | Loopback only, `Host` and `Origin` checks, a one-time key in the address fragment that the page trades for the session key every API call must carry, JSON-only requests of at most 64 KiB, a strict Content-Security-Policy, and writes only inside the `pack` folder of the folder you chose. The one exception is the optional "Format a drive..." button (Windows only), which needs the same key, the typed drive letter, a drive that is removable and is the one that was shown, and Windows' own administrator prompt. |  Keep the address with `#k=` private until your browser has opened it, and stop the wizard (Ctrl+C) when you are done. A program that can read the console window of the wizard can use it. |
| **Someone changes the stick.** Another person edits a pack that was out of your sight. | `llm-run` refuses paths that leave the pack (including through symbolic links), and `verify` finds a model that no longer matches its hash. | `verify` does not hash `llama-server`, and `pack.json` itself can be edited. Treat a stick that left your hands like any untrusted program: do not run it, or rebuild it. |

## Chats on the stick, skills and mods

- **Chat history.** By default `llm-run` opens your normal browser, which keeps the chats on that PC, and writes no browser profile to the stick. With `--stick-browser` it opens Chrome, Brave or Chromium with a profile in the pack's `data/browser` folder, and the conversations are stored there, on the stick, unencrypted: anyone who gets the stick can read them. Delete `data/browser` to erase them. Do not sign in to any account in that window: a browser that is signed in copies passwords, autofill data, history and extensions onto the stick. Edge is never used for this because it signs a new profile in with the Windows account of the PC by itself (found in a test on 2026-12-14, when the profile on a test stick held the person's account and synced data); there is no command-line option against it. `llm-run` refuses a profile where it finds an account or sync turned on.
- **`--skills`.** It starts llama-server with `--tools read_file,file_glob_search,grep_search`: three read-only tools, always that exact list (never the ones that write files or run commands, `--agent` or MCP servers). They can read any file your user account can read, not only the pack, and a model can be told by a prompt to read a file you did not mean to share. Off by default. The "Files" box on the selector page does exactly the same for the model you start from it: it is off until you tick it, and the page shows this warning next to it.
- **Cookies, keys and what is written.** Measured on 2026-12-22 with a real pack (llama.cpp b13171, Windows): the launcher page, the chat page and the API set no cookie. The programs keep nothing in the browser (only the wizard page keeps its session key and the id of the running job in `sessionStorage`, which the browser drops when the tab closes). The Hugging Face token comes only from the `HF_TOKEN` environment variable: it is never accepted on the command line, never written to a file, removed from the environment of llama-server, and sent only to Hugging Face (it is dropped on a redirect to another host). The local server has no API key and listens on 127.0.0.1 only. After a real conversation, the pack's `data/` folder held only `logs/llama-server.log` (startup messages), and a unique phrase typed into the conversation was found in none of the pack's text files. With the Files box ticked, llama-server answered 403 to a request that carried the `Origin` of another website and to one with a forged `Host`, so a web page open in the same browser could not use the file tools. What stays outside our control is the chat history: the browser keeps it (see "Chat history" above), and the text of any file the model read is part of that conversation.
- **`mods/`.** Nothing in it is run, and nothing from it will be run by default in a future version.

## What has not been verified

So you do not have to guess, this is the list of things we have **not** tested:

- The real llama-server in the **automated tests**. They use a small fake server, so the checks above cover the launcher, the pack and the selector, not the real inference program. A real llama.cpp release (b12842) with three real models was run once by hand on one Windows PC with the CPU backend, and it started and answered; that was a functional try, not a security review of llama-server.
- A **physical** clean Windows PC without the Visual C++ runtime, with and without `add-vcruntime`. A clean Windows 11 virtual machine was tested once.
- Graphics cards beyond the ones measured (CUDA and Vulkan are the two ways of using a graphics card instead of the processor). Both were measured on 2026-12-23 on one NVIDIA RTX laptop GPU, and Vulkan on the Intel integrated graphics of the same laptop; the owner reports that it also worked on an AMD PC with Windows 10 and Windows 11, but the card and the results were not recorded.
- A real USB stick.
- The "Format a drive..." button on a real stick, and its administrator prompt (UAC) on a PC where the wizard is not already administrator (it was tried only in a virtual machine, in an administrator session, on a virtual USB disk), and formatting a drive that is in use or larger than 32 GB.
- The wizard used by a person in a browser. Its automated tests use fake servers on this computer; it was also run once against the real GitHub and Hugging Face (2026-11-30), driven by a script, not by a person. Its security checks were tested with requests made by test code, not with a hostile web page in a real browser.
- Linux and macOS. They compile and the automated tests run on Ubuntu in CI. One real model ran on Linux in a virtual machine and one on a macOS CI runner (see above), but nothing was tried on a real Mac or with a real stick. No real Mac is available to the project owner for now, so macOS stays untested on hardware until someone with one tries it.
- Pulling the stick while `llm-run` runs. `llm-run` checks `pack.json` about every 2 seconds and, after two failed reads in a row, stops `llama-server` and exits with code 1 (a read that does not answer counts only after about 15 seconds without any answer, so a slow stick does not stop a healthy model). It drops the cached pages of `pack.json` only on Linux amd64 and arm64; on macOS and other Linux processor types the read may be served from the system cache, so detection may not fire. On Linux it was tested with a simulated stick (a loop device switched to error through device-mapper): in the page mode (idle and while the model loads) and in the terminal mode (idle) it printed a clear message, no `llama-server` was left and the stick unmounted correctly. The terminal mode while the model loads was not tested, and pulling the stick has not been tried on macOS or other Linux processor types. On Windows it was tested the same way, with a simulated removal in a virtual machine (the stick forced off with a dismount): in every test `llama-server.exe` was gone within 0.2 to 11 seconds. Usually `llm-run` printed the message above and exited with code 1; in some tests Windows itself ended `llm-run.exe` first (exit code 0xC0000006, because the program runs from the removed stick) and no message was shown.
- How other antivirus products and SmartScreen react to the built programs, and how Windows Defender reacts on other PCs or settings. Defender raised no alert on one PC (see above) and the USB rule described above has been measured; nothing more.

If you test one of these, we would like to hear about it.

Related pages: [README](../README.md), [usage.md](usage.md), [architecture.md](architecture.md), [models-and-licenses.md](models-and-licenses.md), [NOTICE.md](../NOTICE.md).
