# How it works (README animation)

Source for the light and dark loops at the top of the repository README:

- `../how-it-works-light.gif`
- `../how-it-works-dark.gif`

`index.html` is the scene. The names on it are the fictional demo team. The stages follow the product: a Claude Code session redacted on the laptop (`[REDACTED:…]` from `analyzer/redact.py`), facts (`decision`, `gotcha`) and entities (`ticket`, `service`, `file`) from `analyzer/extract.py`, then SQLite `docs` (FTS5 / BM25) and `relations` (here `references` and `fixes`). The last column is the MCP `ask` tool: a keyword hit, and the one-hop neighbor walk in `analyzer/search.py`.

## Regenerate

From this directory, with Google Chrome and ffmpeg installed (gifsicle optional, makes the file smaller):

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
