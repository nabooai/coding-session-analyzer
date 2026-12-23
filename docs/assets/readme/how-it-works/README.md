# How it works (README animation)

Source for the light and dark loops at the top of the repository README:

- `../how-it-works-light.gif`
- `../how-it-works-dark.gif`

`index.html` is the scene, in the landing palette: paper, the Source Serif 4 wordmark, Inter, and the graph node colors. Names are the fictional demo team in `server/ui/src/landing.ts`. Pi and Claude Code are the harnesses `analyzer/harness.py` parses. Codex, Cursor, and GitHub Copilot stay marked next, as on the landing.

The harness marks are the PNGs the landing already serves from `server/ui/public/logos/`. They are not redrawn. The Ring and the search mark are the product glyphs in `server/ui/src/main.ts`. The four small stage marks in the corner are original geometry in that same ink.

The motion: a session drops in from a live harness, a key becomes `[REDACTED:openai_key]` (`analyzer/redact.py`), a decision and a gotcha plus a ticket, a service, and a file settle into the graph (`analyzer/extract.py`), and `ask` lights an FTS5 hit plus the one-hop `fixes` edge (`analyzer/search.py`).

## Regenerate

From this directory, with Google Chrome and ffmpeg installed:

```sh
node render.mjs
```

That writes both GIFs into `docs/assets/readme/`. One theme:

```sh
node render.mjs --theme light
```

Stills, for checking a timestamp in milliseconds:

```sh
node render.mjs --at 0,4500
```

Those PNGs land in `shots/` and are not committed. The loop is 10 seconds at 12 fps. `t=0` and the last frame are the same finished picture, which is also what GitHub shows before the GIF plays.

The docs site landing uses the light GIF. `render.mjs` does not copy it. After regenerating, update the symlink `docs-site/assets/how-it-works-light.gif` if you replace the file rather than overwrite it.
