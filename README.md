# Gormlin

Gormlin is a desktop workspace for AI conversations and agent work. Its source
brings provider and account selection, persistent conversations, a built-in
browser, workspace tools, local memory, and configuration into one application.

This repository is an active engineering checkout, not a release announcement.
Capabilities present in source should not be read as proof that a particular
packaged build has been qualified; a successful build alone is not runtime
qualification.

## Providers

The current route catalog includes Anthropic Claude subscription and API routes,
OpenAI Codex subscription and OpenAI API routes, Gemini API, Ollama Cloud
(API-key and signed-in routes), and local Ollama. Anthropic is supported.

The routes use different account types: Claude subscription reads Claude Code
sign-in credentials; Claude API uses an Anthropic API key. Codex subscription
uses the signed-in Codex app-server account; OpenAI API uses an API key. Gemini
API and Ollama Cloud use their provider credentials. Local Ollama sends to the
configured local Ollama endpoint. Selecting a model does not change which
account or payer is used. See [provider setup](docs/howto/provider-setup.md).

First-run setup asks for a provider and starting model, then checks local
embeddings. The default embedding model is `qwen3-embedding:0.6b` through Ollama;
it is for local memory embeddings, not the chat model. If Ollama is missing,
setup offers installation and model download with permission. Setup can also be
opened later from Admin.

## Build from source

Build instructions and platform prerequisites are in [Building Gormlin](docs/BUILDING.md).
The supported build targets are Windows, Apple Silicon macOS, and Linux x86-64.
The macOS build is ad-hoc signed; it is not Developer ID signed or notarized.

## Data and diagnostics

The default profile lives at `%LOCALAPPDATA%\Gormlin` on Windows and
`~/.gormlin` on macOS and Linux, unless the profile selector file
`~/.gormlin-default-profile` names another. On Windows, double-click
`dist\gormlin.exe` (or pin it to Start or the taskbar); only its window opens.
The Windows `run-gormlin.cmd` launcher starts the same build from a terminal
with the same profile. To choose paths explicitly, use `--data-root DIR` and, when adopting an
existing profile, `--adopt-profile-from DIR`; an initialized destination is
preserved. Keep Gormlin closed while arranging profile copies.

Upgrading an existing Jobs profile? Close Gormlin, back up the profile, then
[prepare recovery once](docs/manual/install.md#upgrading-a-jobs-profile) with
the new binary before launching it. Normal startup does not rebuild missing
indexes by reading job history.

Run `gormlin --help` for command-line options. `gormlin --debug-list` prints
available diagnostic modules; `gormlin --debug=module1,module2` enables selected
modules and `gormlin --debug=all` is an explicit all-module choice. `gormlin --log-level=info` sets the logging level (trace, debug, info, warn, error; default warn). `--version`
prints the build identity. `--dump-transcript` prints conversation data as JSON;
use it only when that output is intended for your terminal or destination.

## License

Gormlin is licensed under the [MIT License](LICENSE). The bundled browser engine
and other third-party components retain their own notices and terms.
