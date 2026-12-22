# Security policy

## Supported versions

portable-llm is in early development; the first release is 0.1.0. Only the latest release and the latest commit on the default branch receive security fixes.

## How to report a vulnerability

**Please do not open a public issue for a security problem.**

Use GitHub private vulnerability reporting instead:

1. Open the **Security** tab of this repository.
2. Choose **Report a vulnerability**.
3. Describe the problem.

This keeps the details private between you and the maintainer until a fix is ready.

Please include:

- what you found and which part of the project it affects (for example `llm-pack`, `llm-run`, `llm-wizard`, the selector page, or a script);
- the steps to reproduce it, and the version or commit you tested;
- what an attacker could achieve with it;
- your operating system.

Never paste a real access token, password or private key into a report. Replace it with a placeholder.

## What to expect

This is a small volunteer project, so there is no guaranteed response time. The maintainer will read every report, say whether it is accepted, and credit you in the changelog if you wish once a fix is published.

## What counts as a vulnerability

Examples that are in scope:

- a crafted archive (.zip or .tar.gz) that writes outside the pack folder when added with `llm-pack add-runtime`;
- a way for a web page in your browser to make the selector page start or change things (for example through DNS rebinding);
- a Hugging Face access token that ends up in a log, an error message, `pack.json` or any other file;
- a path that lets a pack read or write outside the pack folder.

Examples that are out of scope here:

- problems in llama.cpp itself or in a model file: please report them to the llama.cpp project or to the model's author;
- the local API having no password: this is documented in [docs/security-and-antivirus.md](docs/security-and-antivirus.md). Reports about access from other programs on the same PC are welcome only if they show a way around the documented limits;
- antivirus warnings about unsigned programs (see the same document).

## Background

How the project handles secrets, local ports and downloads is described in [docs/security-and-antivirus.md](docs/security-and-antivirus.md).
