# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

Deep Space Place (deepspaceplace.com) — an astrophotography portfolio and tools website. Converted from PHP/MySQL to Go/HTMX/SQLC/SQLite. Hosted on Linode (Debian), deployed via GitHub Actions on push to `main`.

## Build & Run

```bash
# Local dev (Windows) — builds exe then runs with .env loaded
build.bat

# Run existing exe (or build first if missing)
run.bat

# Linux production build (static binary, no glibc dependency)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o deepspaceplace ./cmd/server/

# Run tests
go test -v ./...

# Regenerate SQLC after editing db/queries.sql or db/schema.sql
sqlc generate
```

Requires `.env` file (copy `.env.example`). Variables: `PORT` (default 8485), `BIND_ADDR` (default empty = all interfaces; set `127.0.0.1` for local test instances), `PROD`, `ADMIN_PASSWORD`.

## Architecture

Pure Go HTTP server (no framework, standard `net/http`) in `cmd/server/main.go`. Port 8485 locally, 8686 in production behind Caddy.

### Routing & Handlers (`handlers/`)

- **static_pages.go** — `Render()` / `RenderPartial()` helpers, index page, static page handler, favicon/robots.txt
- **gallery.go** — `/images` and `/images/partial` (HTMX). Sorting, filtering by type/camera/scope/date, pagination (max 120/page)
- **show.go** — `/show?id=X` individual image detail with prev/next navigation, RA/Dec coordinate display
- **skymap.go** — `/skymap` interactive map + `/api/observations` JSON (plate-solved images only)
- **converter.go** — `/converter` RA/Dec decimal ↔ HMS/DMS conversion (server-side math, HTMX response)
- **moon.go** — `/moon` 30-day rise/set forecast with date + location selectors (IANA zones via `time/tzdata`, so DST is correct) using `github.com/exploded/riseset`. HTMX partial `moon_table.html`
- **weather.go** — `/weather` + `/api/bom-satellite` proxy (fetches BoM satellite images server-side)
- **report_api.go** — `PUT /api/reports/{skyq|skycam}/{YYYY-MM-DD}`: skyq (imaging, on the NUC) and skycam (all-sky camera, on the Pi) publish one JSON report per night (`github.com/exploded/nightreport`). Bearer key per source (`REPORT_KEY_SKYQ`, `REPORT_KEY_SKYCAM` in `.env`); validated, media restricted to the allsky S3 bucket or `data:image/jpeg`, stored in the `night_reports` table. Use `https://deepspaceplace.com`, not `www.` — www 301s and a redirected PUT loses its body
- **reports.go** — `/reports/` lists every night; `/reports/YYYY-MM-DD` renders both reports for a night in the site layout, charts drawn by `nightreport.RenderChart`. Anything else under `/reports/` is a 404 (the pre-API HTML reports and their URLs were retired 2026-11-05). `no-cache` + `Last-Modified` (never earlier than server start, so a deploy's CSS reaches returning browsers)
- **egypt.go** — `/egypt/`, the standalone Egypt trip page. Content is in `templates/egypt/trip.json`, layout in `templates/egypt/index.html`; the server renders every day, site and video plate (for search engines, link previews and no-JS readers) once at startup, and the page's script adds the map, photo viewer and lightbox from the same data embedded as JSON. Photos, thumbs and videos are in `static/egypt/photos/`, which is **gitignored and not deployed by CI**: new or renamed media must be copied to `/var/www/deepspaceplace/static/egypt/photos/` on the Linode by hand. `/egypt/photos/` is served with a 7-day immutable cache behind Cloudflare, so never reuse a filename for different content. `TestEgyptMediaExists` checks every referenced file exists locally
- **admin.go** — Cookie-based auth, CRUD for images. Protected by `adminAuth` middleware, password from `.env`
- **platesolve.go** — admin Solve button: submits the image URL to nova.astrometry.net (`ASTROMETRY_API_KEY`; `ASTROMETRY_API_BASE` points it at a stand-in server), records the job as `p`, and a watcher goroutine (resumed at boot) writes the result
- **pastesolve.go** — the backup when nova is down: the admin list's Paste button takes FITS WCS cards (crux's "Copy plate solve", or a `.wcs` file's text), converts them with `wcs.TANFromHeader(...).Summary()` into nova's conventions, rescales for a downsized upload, and stores them through the same `recordSolve`
- **middleware.go** — RequestLogger, SecurityHeaders, CacheStaticAssets (7-day immutable for `/static/`), CacheImages (1-day, not immutable, for `/images/`: the admin upload can replace a photo under the same name)

### Templates (`templates/`)

Per-page template sets (`map[string]*template.Template`) — each page is parsed with `base.html` + its own template + any partials. This avoids Go's shared namespace issue with `{{define "content"}}`. Custom function: `safeHTML`.

- `base.html` — layout with navbar, Bootstrap
- `templates/pages/` — static content pages (equipment, observatory, etc.)
- `templates/admin/` — login, list, edit forms
- Partials: `gallery_grid.html`, `converter_result.html`, `moon_table.html`

### Database

SQLite via `modernc.org/sqlite` (pure Go, no CGO). SQLC generates Go code from SQL.

- `db/schema.sql` — single `images` table (31 columns: catalog numbers, equipment, plate-solve data, metadata)
- `db/queries.sql` — all queries (list, filter, paginate, prev/next, CRUD)
- `internal/database/` — SQLC-generated code (`queries.sql.go`, `models.go`, `db.go`)
- `db/seed.sql` — initial data import
- `sqlc.yaml` — SQLC config

### Static Assets (`static/`)

CSS: `bootstrap.css`, `dsp.css`. JS: `bootstrap.bundle.js`, `htmx.min.js`. Astrophotography images in `static/` subdirectories.

### Key Dependencies

- `github.com/exploded/riseset` — moon/sun rise/set calculations. Uses pseudo-version pinned to commit. Check `AlwaysAbove`/`AlwaysBelow` before displaying `Rise`/`Set` strings.
- `modernc.org/sqlite` — pure Go SQLite driver

## Deployment

Push to `main` triggers GitHub Actions (`.github/workflows/deploy.yml`):
1. Tests run (`go test -v ./...`)
2. Builds static Linux binary (`CGO_ENABLED=0`)
3. SCPs binary + assets to Linode
4. Runs `deploy-deepspaceplace` script (stops service, replaces binary, restarts)

Deploy script at `scripts/deploy-deepspaceplace`. Server setup via `scripts/server-setup.sh`. Systemd service runs as `www-data`.

## Conventions

- `.gitattributes` enforces LF line endings for all text files (required for Linux deployment)
- HTMX is used for gallery interactions and converter — partial responses via `RenderPartial()`
- 19 static pages share a single `StaticPage()` handler factory
- The `/images/` directory (user uploads) is gitignored — served as a static file directory at runtime
