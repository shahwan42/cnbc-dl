# cnbc-dl

<p align="center">
  <img src="docs/copyright-banner.svg" alt="Caution — educational use only. cloudnativebasecamp.com forbids downloading platform content." width="100%"/>
</p>

> [!CAUTION]
> **For personal learning use only.** cloudnativebasecamp.com explicitly forbids downloading or sharing platform content. The platform's official statement:
>
> > المحتوى محمي بقوانين حماية الملكية الفكرية واى تحميل او مشاركة للمحتوى تعتبر سرقة بموجب القانون
> >
> > *(Content is protected by intellectual property laws; any download or sharing of the content is considered theft under the law.)*
>
> Any download made with this tool violates the platform's copyright. This project is published purely as an educational exercise in CDP automation, Turnstile handling, and Go CLI design. Do **not** redistribute downloaded material. You are solely responsible for how you use this code.

A macOS CLI that downloads full courses from [cloudnativebasecamp.com](https://cloudnativebasecamp.com) — videos, PDF slides, code snippets, and external resource links — by driving a chromium-based browser via Chrome DevTools Protocol. Run it, pick courses from a TUI, hit Enter.

## Install

```bash
brew install yt-dlp ffmpeg
go install github.com/shahwan42/cnbc-dl@latest
```

Or grab a prebuilt binary from the [releases page](https://github.com/shahwan42/cnbc-dl/releases).

You also need any chromium-based browser installed (Brave, Chrome, Chromium, Edge, or Arc). The first run will auto-detect it.

## Quick start

```bash
cnbc-dl
```

First run:
1. A browser window opens. Log in to cloudnativebasecamp.com once. Re-run `cnbc-dl`.
2. The course list TUI appears. Use ↑/↓ to move, Space to toggle, `a` to toggle all, Enter to download.
3. Downloads land in the current directory (one subdirectory per course).

You can also pass a course URL directly to skip the TUI:

```bash
cnbc-dl https://cloudnativebasecamp.com/courses/terraform/
```

## Configuration

| Flag | Default | Description |
|------|---------|-------------|
| `-output-dir <dir>` | `.` | Root output directory |
| `-workers <N>` | `4` | Parallel browser tabs during extraction (max 10) |
| `-browser <path>` | auto-detect | Path to a chromium-based browser binary |
| `-cdp-port <port>` | `9222` | Chrome DevTools Protocol port |
| `-yes` | off | Skip interactive prompts (assume yes) |
| `-version` | — | Print version + commit and exit |

The session (cookies, login) is stored in `$XDG_DATA_HOME/cnbc-dl/browser-profile` or `~/Library/Application Support/cnbc-dl/browser-profile` so you only log in once.

## Troubleshooting

- **Turnstile failures.** Cloudflare's Turnstile occasionally fails to resolve in time and a lesson's video URL comes back empty. Just re-run the same command — cached lessons are skipped, only the empty ones retry.
- **"No chromium-based browser found."** Install Brave, Chrome, Chromium, Edge, or Arc — or pass `-browser=/path/to/binary`.
- **Login screen keeps reappearing.** Some browsers tie cookies to OS keychain entries that don't transfer to a fresh `--user-data-dir`. Log in once in the window cnbc-dl opens; that profile is reused on subsequent runs.
- **Slow downloads.** Bunny CDN throttles at ~150–200 KB/s. A 80-lesson course is normally 4–8 hours.

## Out of scope

Linux/Windows support and a Homebrew formula are not implemented yet. PRs welcome.

## License

[MIT](LICENSE)
