# Security

## Reporting a vulnerability

Please report vulnerabilities privately through GitHub: **Security → Report a vulnerability** on this repository. Do not open a public issue. Include the steps to reproduce and the platform you saw it on.

## Security model

`d1` runs on your machine, as you, and wraps a CLI you already trust. It is built around these rules:

- **Your Claude and Codex credentials never touch `d1`.** The CLI sends its own auth headers, and the proxy forwards them unchanged to the fixed upstream (`api.anthropic.com`, `api.openai.com` or `chatgpt.com`, or the `ANTHROPIC_BASE_URL` you already set). The proxy never adds credentials and cannot be pointed at another host by a request.
- **Only the new prompt leaves your machine for classification.** Each new turn's prompt text goes to OpenRouter (and Microsoft-Decision-1) with your OpenRouter key. Tool output, file contents and earlier conversation are not sent.
- **The proxy listens on loopback only**, on a random port, for the lifetime of the wrapped CLI.
- **Everything `d1` writes stays under your home directory.** The config and key file are in `~/.config/d1-router`, and the decision log, debug log, session status files and the settings file passed to Claude Code are in `~/.local/state/d1-router`. Nothing goes in a shared temp directory that another user on the machine could create first.
- **Directories are checked before use.** Before writing status or settings, `d1` refuses a directory that is a symlink or belongs to another user, then makes it `0700`. Files are created `0600`.
- **API keys come only from places you control:** the `OPENROUTER_API_KEY`, `JEV_API_KEY` and `TYPESAFE_API_KEY` environment variables, `~/.config/d1-router/env`, and (for a TypeSafe key only) jev-router's `~/.jev-router.env`. A `.env` in the current directory is ignored, so a cloned repository cannot have your prompts classified under its own account.
- **A key is only sent to the provider that issued it:** an OpenRouter key goes to the OpenRouter endpoint and a TypeSafe key to the TypeSafe endpoint, whichever classifier is chosen.
- **Session ids are sanitised** before they become file names, so a request cannot write outside the status directory.

## Known issues

These are open. Each has a workaround until it is fixed.

### Chained status line from project settings (medium, unconfirmed)

If you already have a status line, `d1 claude` keeps it by reading `statusLine.command` from `./.claude/settings.json` (then `~/.claude/settings.json`) and running it inside its own status line. Because that command reaches Claude Code through a `--settings` file, a status-line command from an untrusted repository might run without Claude Code's usual folder-trust prompt.

**Workaround:** set `D1_NO_STATUSLINE=1` when working in repositories you do not trust.

### `log_prompts = false` does not cover status files (low)

`log.log_prompts = false` keeps prompts out of `decisions.jsonl`, but the per-session status files still store the full text of the last 20 prompts, for up to 7 days. They are owner-only.

### The proxy does not authenticate callers (low)

Any local process, or a web page sending a blind `POST`, that finds the proxy's random port can make it call the classifier, which bills your OpenRouter key. No credentials are exposed, because the proxy adds none.

## Debugging options

`D1_DUMP` writes complete request bodies, including your conversation, to the path you give it. `D1_DEBUG` logs routing decisions. Turn both off when you are done with them.
