# 0001: Go for the tools, llama.cpp as the runtime

Status: accepted

Date: 2026-11-29

## Context

The goal: put a language model on a USB stick, plug the stick into a PC, and chat with the model. The PC has nothing installed for it.

The constraints:

- Windows comes first. Linux and macOS should be possible later.
- The person may have no administrator rights, so nothing can need an installer.
- No Ollama and no LM Studio. Both need installing, and the point is to avoid that.
- The users are beginners. They should not have to set up Python, drivers or build tools to run a pack.
- The repo is public. It must not contain binaries or model weights, so the person has to be able to bring their own.

Some terms. A GGUF file is a single file that holds a language model. The "weights" are the numbers inside it that make up the model. llama.cpp is an open-source program that runs GGUF models, and `llama-server` is its program that serves a model over HTTP. The "runtime" is the program that actually runs the model; here it is `llama-server`. A backend is the kind of hardware used for the work: CPU, CUDA (NVIDIA graphics cards) or Vulkan (many other graphics cards). A "pack" is one folder that holds the tools, the models and the runtime. A "static binary" is one executable file that needs no other files next to it. A "child process" is a program that another program starts and controls. "Supply-chain risk" is the risk that code you depend on, written by others, is changed or malicious. PyInstaller is a tool that bundles a Python program into one executable. llamafile is a project that bundles a model and its runner into one executable.

## Decision

1. The tools are three Go programs: `llm-pack` (builds and checks packs), `llm-run` (launches a pack) and `llm-wizard` (a browser page that builds a pack). They use only the Go standard library, with no third-party packages. `scripts/build.ps1` builds them with CGO disabled (so no C code is linked in), so each result is a single static binary for one system.
2. The runtime is the official `llama-server` build from llama.cpp. The user adds it to the pack (`llm-pack add-runtime`). It is never stored in this repo.
3. `llm-run` starts `llama-server` as a child process, waits for its `/health` endpoint to answer, then opens its built-in web page for chatting. That health check is the only use the launcher makes of the server's HTTP API today. It does not link llama.cpp into its own code.
4. A pack is a plain folder. A file called `pack.json` lists its models (with size and SHA-256 hash) and its runtimes (with system, backend and, when you give it, the llama.cpp release).

## Consequences

Good:

- A pack runs with nothing installed: copy the folder, run `llm-run`.
- The runtime is the official llama.cpp build, so new llama.cpp features and fixes arrive by replacing a folder, not by changing our code.
- Several models and several backends (CPU, CUDA, Vulkan) can live in one pack, and the user picks at launch.
- A pack is easy to inspect: it is only files and one JSON file.
- No dependencies means little supply-chain risk and nothing to update in the tools.

Bad:

- Go has to be installed, but only to build the tools from source. People who only use a pack do not need it.
- The automated tests use a fake `llama-server`. Behaviour with a real model and a real `llama-server` is checked separately: it was run once by hand on 2026-11-29, on one Windows PC with the CPU backend, with llama.cpp release b12842 and three models, and it worked; one model was also run with the Vulkan backend on that PC's NVIDIA laptop GPU. Other PCs, CUDA, other graphics cards and a clean physical Windows PC are not verified.
- The command-line flags of `llama-server` can change between llama.cpp releases. The launcher passes `-m`, `--alias`, `--host`, `--port`, `-c` (context size, 8192 unless `llm-run --ctx` says otherwise), `-np 1` and `--jinja`, plus `--n-gpu-layers` when a GPU backend is chosen and `--threads` when `llm-run --threads` is given. If a release renames one, the launch can fail. That is why `pack.json` can record the runtime version: `llm-pack add-runtime --version` stores it, but it is optional, so give it when you build a pack.
- The user must download the runtime themselves and choose the right build. A CUDA build also needs its matching CUDA DLL zip (a second download with the NVIDIA library files that build needs; you add it with `--extra-archive`).
- The Windows llama.cpp programs need the Microsoft Visual C++ runtime DLLs, which a clean PC may not have. `llm-pack add-vcruntime` copies them from the PC that builds the pack, but they stay under Microsoft's terms and the effect on a clean PC was tried once, in a virtual machine, and not on a physical PC.
- Windows is the tested system. The Linux and macOS builds compile but are untested on a real machine, and exFAT, the format for a stick that moves between systems, has no execute permission bit.

## Alternatives considered

- Python with PyInstaller: workable, but the executables are bigger, antivirus programs flag them as false positives more often, and a virtual environment is needed to build them. Rejected for beginners on locked-down PCs.
- A single-file llamafile (one executable that contains the model): very simple to hand over, but on Windows an executable must stay under 4 GB, so large models need an external weights file anyway. It also gives less control over several models and backends on one stick. Reasonable for one small model; not for a flexible pack.
- Depending on Ollama or LM Studio: the best user experience once installed, but installing is exactly what we want to avoid. Rejected.
- Embedding llama.cpp through a language binding: one process and no HTTP, but CUDA wheels and builds on Windows are fragile, and a bug in the library would crash the launcher. Rejected in favour of a separate process.
