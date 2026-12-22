# Models and licenses

**This page is not legal advice.** It explains in plain words what a license is and what this tool does and does not do about licenses. It cannot tell you what you are allowed to do in your situation. Only the license texts themselves, and a lawyer if the stakes are high, can do that. If you only use a pack on your own computer, you can mostly skip this page. It matters when you hand a pack to someone else: a friend, a customer, a school, a download page.

## The three kinds of license in a pack

A pack is a folder. It holds three things that come from three different places, and each one has its own license. A license is the text in which the owner says what other people may do with their work.

| What | Where it comes from | Its license | Where to read it |
|---|---|---|---|
| This tool (`llm-pack`, `llm-run` and `llm-wizard`) | This repository | PolyForm Noncommercial 1.0.0. Free for personal use, study, research, hobby projects and noncommercial organizations, as long as you keep the license terms and the `Required Notice:` line with any copy. Companies and any commercial use need a commercial license: see [commercial-license.md](commercial-license.md). | [LICENSE](../LICENSE) |
| The runtime (llama.cpp, the program that actually runs the model) | The official llama.cpp releases | The llama.cpp license. [NOTICE.md](../NOTICE.md) says it is MIT. Open the copy inside your pack to see the exact text. | `licenses/llama.cpp-LICENSE.txt` inside the pack |
| Each model (the big `.gguf` file, which holds the numbers that make up the model) | Whoever published it, often through Hugging Face (a website where people share models) | Its own license. It is different for every model and can be much stricter than MIT. | The model's page, and `licenses/` inside the pack if it was saved there |

The license of this tool does not cover the model or the runtime, and it gives you no rights over them. A model does not get the tool's terms just because it sits in a pack made by the tool, and the tool's noncommercial limit does not become the model's.

A Windows pack can also hold a fourth kind of file. If you run `llm-pack add-vcruntime`, Microsoft Visual C++ runtime libraries (`vcruntime140.dll`, `vcruntime140_1.dll` and `msvcp140.dll` for x64; only `vcruntime140.dll` and `msvcp140.dll` for arm64) are copied from the PC that builds the pack into the runtime folder, so that the llama.cpp programs should be able to start on PCs that do not have them (tried once in a clean Windows 11 virtual machine, not on a physical PC). Those files belong to Microsoft and stay under Microsoft's own license terms, which are neither MIT nor the llama.cpp license. The command writes a notice about them to `licenses/vcruntime-NOTICE.txt`, but it does not read Microsoft's terms for you. Before you share a pack that contains them, check that Microsoft's redistribution terms for these files allow it, or build the pack without `add-vcruntime` and let the other person install the Microsoft Visual C++ Redistributable.

## What a model license is and why it matters

A model is a work that somebody made, usually at great cost. The person or company that published it decides the terms. In practice, model licenses differ in questions like these:

- Can you use it for a business or a paid product, or only for personal and research use?
- Can you give a copy to other people, or must they download it from the original source themselves?
- Do you have to include a notice, a copyright line or the license text when you pass it on?
- Do you have to accept the license first, for example by clicking a button on the model's page?
- Are there topics or uses the license forbids?

Some models allow almost everything. Some allow commercial use but not redistribution. Some require a notice. Some need you to accept the terms before you can download them. You cannot guess which case you are in: you have to read the license of each model.

A pack makes sharing easy, which is exactly why this matters. Copying a USB stick takes one minute, but the stick now contains a model, and the model's terms travel with it.

## What this tool does to help

First, what it never does: this repository does not contain any model or any llama.cpp binary. The tools only copy or download them when you ask, and each file stays under its own license (see [NOTICE.md](../NOTICE.md)).

What `llm-pack` does about licenses, as the code works today:

- **`add-model --license <file>`** copies the license text you point to into the pack's `licenses/` folder. It is stored as `licenses/<model id>-<original file name>`, and the model's entry in `pack.json` (the pack's list of what it contains) records the path. If a file with that name already exists in `licenses/`, the command stops with an error instead of overwriting it. A license file larger than 10 MB is refused.
- **`add-model` without `--license`** still works. The model is added, and the tool prints a warning: the model has no license file, and you should add one so the pack can be distributed legally. The tool does not stop you.
- **`add-hf`** downloads a model from Hugging Face. Before it downloads the model, it tries to fetch a file called `LICENSE`, then `LICENSE.md`, then `LICENSE.txt` from the top level of that Hugging Face repository. If it finds one, the text is saved into `licenses/` the same way as above.
- **`add-hf` when the repository has none of those three files** still downloads and adds the model. This is the normal case: real model repositories on Hugging Face usually have no license file at their root. It then prints a warning: the model was added WITHOUT a license file, and you should read the model card (the model's description page) and add the license by hand before distributing the pack. Note that many model pages only name their license on the model card and do not ship a license file, so this case can happen. Also note that `add-hf` saves the license of the repository you downloaded from, which is not always the same thing as the license of the original model it was converted from. Read both if they differ.
- **`add-runtime`** copies the llama.cpp license into `licenses/llama.cpp-LICENSE.txt`. It first looks for a file named `LICENSE`, `LICENSE.txt` or `LICENSE.md` inside the archive you gave it (the shallowest one it finds). The official Windows zip has none. If there is none, there are two ways out. With `--url` and an official llama.cpp release address (`https://github.com/ggml-org/llama.cpp/releases/download/<tag>/<file>`), `llm-pack` downloads the `LICENSE` of the same release tag from the llama.cpp repository, tells you it did so, and uses it. In every other case (a file you downloaded yourself with `--archive`, or another address) you must pass one with `--license` (you can copy the `LICENSE` file from the llama.cpp repository on GitHub). **If there is none and no license could be found or fetched, `add-runtime` refuses to continue** and leaves the pack as it was. The error message says that a pack that redistributes llama.cpp must carry its license.
- **`add-vcruntime`** writes `licenses/vcruntime-NOTICE.txt`, which says that the Microsoft DLLs stay under Microsoft's terms. It is a notice, not a copy of those terms.
- **`llm-pack list`** prints a warning for each model that has no license file, or whose license file has gone missing.
- **`llm-pack verify`** reports an error if a license file named in `pack.json` is missing from the pack. It does not fail just because a model has no license file at all: that is only a warning.

Two limits you should know about:

- The tool saves license text. It does not read it, understand it, or decide whether you may share the pack. Saving a file named `LICENSE` is not the same as having permission.
- For the runtime, the tool saves one license text. The CUDA add-on zip that some builds need (`--extra-archive`) is a separate download, and the tool does not save its terms separately. This project has not checked what those terms say. If you plan to share a pack that includes it, look at what that zip contains and where it comes from.

## Before you share a pack

A short checklist. None of these steps is legal advice, they just make sure you have the information you need.

1. Run `llm-pack list <packdir>`. If it prints any "no license file" warning, deal with it first.
2. For each model, open its license file in `licenses/` and read it. Do the same for the model's page on Hugging Face. If the two differ, or if there is no file, the model's page is where to look.
3. Ask yourself what you are doing: is the pack for you only, for people you know, for customers, or for a public download? Check the license for that exact case.
4. Check whether the license asks for something when you pass the model on: a notice, a credit, or that the other person accepts the terms themselves.
5. Open `licenses/llama.cpp-LICENSE.txt` and check that it really is the llama.cpp license.
6. Keep the `licenses/` folder in the pack. Do not delete files from it to make the pack smaller.
7. Run `llm-pack verify <packdir>` to check the pack is complete and nothing is corrupted.
8. If you also hand over the `llm-run` and `llm-pack` programs, include this project's [LICENSE](../LICENSE) with them, because its license asks that copies keep the license terms and the `Required Notice:` line. Handing the programs to a company or using them for paid work needs a commercial license (see [commercial-license.md](commercial-license.md)).
9. If a license is unclear, or you plan to sell something, ask the model's publisher or a lawyer. Do not assume.
10. If you cannot confirm that you may share a model, do not put it in the pack. Give the other person the name of the model and the download address instead, and let them download it themselves.

The pack's `pack.json` records where each model came from (`local` for a file you added from your disk, or `hf:<repo>/<file>` for a download), which helps when you later need to find the original page.

## Models used in this project's examples

The documentation uses two models as examples:

- **Qwen3-0.6B**, Hugging Face repository `unsloth/Qwen3-0.6B-GGUF`, file `Qwen3-0.6B-Q4_K_M.gguf`, about 0.4 GB. It is small enough to test with.
- **Nemotron 3 Nano 4B**, Hugging Face repository `unsloth/NVIDIA-Nemotron-3-Nano-4B-GGUF`, 2.7 GiB (roughly 3 GB) at Q4_K_M (Q4_K_M is one of the sizes the file is offered in; smaller files are lower quality).

What you need to know about them:

- Each model's page states its own license. **You must open it and read it yourself.** This project does not repeat license terms here, because they have not been verified here and they can change.
- Both repositories above are community conversions to the GGUF format, not official releases from the people who made the original models. A conversion has its own page, and the license shown there may be different from the license of the original model. Read both.
- Nemotron's license belongs to the NVIDIA Open Model License family. The exact terms for redistributing quantized GGUF conversions of it could not be confirmed here (quantized means shrunk to a smaller file with some loss of quality). Do not assume that you may put it in a pack and hand the pack out until you have read the license and, if needed, asked.
- At the time of writing, neither repository above is known to list a `LICENSE` file at its top level (the license shows only on the model card; real model repositories usually have none), so `add-hf` will probably print the "WITHOUT a license file" warning for them. This is expected, not a bug. `add-hf` has no `--license` option, so to carry the license text, download the `.gguf` file yourself from the model page, save the license text from the model card into a text file, and add both with `llm-pack add-model E:\pack --file model.gguf --license license.txt`.
- A larger model, Nemotron Nano 9B v2 (6.1 GiB at Q4_K_M), was also tried in the 2026-11-29 test of the project, together with the two above. Its license was not checked for this page: read it before you share a pack that contains it.
- Nothing in this project is a promise that you may share these models. They are examples of how the tool works.

## Models that need you to accept a license

Some Hugging Face models are "gated". That means the model page asks you to log in and accept the owner's terms before you can download the files. Until you do, the download is refused.

With `add-hf`, a refusal looks like this: the command stops with a message that contains "hf: access denied (HTTP 401)" or "(HTTP 403)". It usually starts with "error: fetching the license of user/repo:", because the tool asks for the small license file first. Those are the numbers a website uses to say "not allowed" (401: you did not show who you are; 403: you are not permitted). The message names the model page. Open that page in a browser, log in, read the terms and accept them if you agree.

After that, the tool needs a way to prove it is you. `add-hf` reads an access token (a long secret string) from the `HF_TOKEN` environment variable (a named setting that lives only in the current terminal window). You create the token on the Access Tokens page in your Hugging Face account settings; a read-type token is enough. It has no command-line option for it on purpose, so the secret does not end up in your shell history. In Windows PowerShell, for the current window only:

```
$env:HF_TOKEN = "paste your token here"
llm-pack add-hf E:\pack --repo user/repo --file model.gguf
```

What the message tells you:

- If no token was set, the message says that if you already accepted the license, you should set `HF_TOKEN` and try again.
- If a token was sent, the message says the token was rejected or does not have access to this model. Check that the token is valid and that the account it belongs to accepted the license.

The tool first downloads the small license file; if that is refused, it stops before starting the large model download, so you do not wait for a big file only to be refused. This is not a legal check: the tool does not verify that you accepted any terms. Treat a token like a password: do not paste it into a pack, a document or an issue.

Accepting a license on a model page is an agreement between you and the model's owner. It does not automatically give the people you hand the pack to the same permission. They may need to accept it too.

## Trademarks

Names such as NVIDIA, Nemotron, Qwen, Hugging Face, Windows and others belong to their owners. This project is not connected to any of them. See [NOTICE.md](../NOTICE.md) for the full text.
