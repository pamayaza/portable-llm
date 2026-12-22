# Notice

## What this repository contains

Only the source code, tests, scripts and documentation of `portable-llm`, licensed under the PolyForm Noncommercial License 1.0.0 (see [LICENSE](LICENSE)): free for noncommercial use, and a commercial license is needed for commercial use (see [Commercial license](https://github.com/pamayaza/portable-llm/blob/main/docs/commercial-license.md)).

**This repository does not include or redistribute** model weights, llama.cpp binaries, or any other third-party program. The one third-party file it contains is the Manrope font (two `.woff2` files in `src/internal/webfont/`, SIL Open Font License 1.1, see the table below). The tools in this repository download or copy those files at the user's request, and each one stays under its own license.

The compiled programs of a release (`llm-pack`, `llm-run`, `llm-wizard`) are built with Go and contain the Go runtime and standard library (BSD 3-Clause License). **The full text of every license named here is in `docs/third-party-licenses.txt`, and each release archive carries it as `THIRD-PARTY-LICENSES.txt`.**

## Third-party files and software

The font is embedded in `llm-wizard` and `llm-run` and served from their own page; the pages load nothing from the internet. Its license text is `src/internal/webfont/OFL.txt` in the source and `OFL-Manrope.txt` in each release archive.

| Component | Role | License |
|---|---|---|
| [Go](https://go.dev) runtime and standard library | Built into every compiled program | BSD 3-Clause License |
| [Manrope](https://github.com/googlefonts/manrope) font, latin and latin-ext subsets | Page typeface, embedded in the programs | SIL Open Font License 1.1 |
| [llama.cpp](https://github.com/ggml-org/llama.cpp) | Inference runtime and server (`llama-server`) | MIT |
| Microsoft Visual C++ runtime DLLs (only if you run `add-vcruntime` or leave the Visual C++ option of `llm-wizard` ticked, as it is by default) | Lets the Windows llama.cpp programs start | Microsoft's own terms; not distributed in this repository |
| NVIDIA CUDA runtime DLLs (only if you add a CUDA DLL zip with `--extra-archive`) | Needed by the CUDA builds of llama.cpp | NVIDIA's own terms; not distributed in this repository; not checked here |

When `llm-pack` or `llm-wizard` builds a pack it copies the llama.cpp license into the pack's `licenses/` folder and, when one is given or found, the license text of each model (otherwise it warns you), so a pack passed to someone else carries its legal notices.

## Models

Every model has its own license, which may restrict redistribution or use. Check the license of each model before you share a pack that contains it. See `docs/models-and-licenses.md`.

## Trademarks

NVIDIA, Nemotron, Meta, Llama, Hugging Face, Qwen, Microsoft, Windows and all other product names are trademarks of their respective owners. They are used here only to say which software or models the tool works with. This project is **not affiliated with, endorsed by, or sponsored by** any of them.
