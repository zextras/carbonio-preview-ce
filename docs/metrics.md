<!--
SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>

SPDX-License-Identifier: AGPL-3.0-only
-->

# Metrics

Scraped from `GET /internal/metrics` on the service listener (`carbonio.service.host`:`carbonio.service.port`,
`127.78.0.6:10000` by default). The path is fixed, like in the Quarkus services, and it is not part of the OpenAPI
document. The service mesh exposes it on port 21504 (sidecar `expose`); the intentions never let a public route reach it.

The body is the Prometheus text format (`text/plain; version=0.0.4`), which is also what a Prometheus 3 scrape receives
from the Quarkus services. Every series carries the label `service="carbonio-preview"`.

Counters and timers are in memory, per instance, and start at 0 on every boot. Unless noted, every label combination
listed below exists from startup. The usage gauges are database-wide and refreshed every
`carbonio.metrics.usage.refresh-interval`; they appear after their first successful refresh and keep their last value if
a later refresh fails. Nothing here takes a CPU slot or adds I/O to a request: gauges read in-memory state when scraped,
and the database queries of the usage gauges run on their own goroutine.

Durations are histograms in seconds (`_bucket`, `_sum`, `_count`). There is no `_max` series: Micrometer's `_max` has
no counterpart in the Prometheus Go client, and the dashboards use quantiles from the buckets instead. Unless noted the
buckets are 0.005, 0.025, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120 seconds.

## HTTP server

| Metric | Labels | Meaning |
| ------ | ------ | ------- |
| `http_server_requests_seconds_*` | `method`, `uri`, `status`, `outcome` | Every request the service answered, from the moment it entered the handler chain until the handler returned (the response is written synchronously, so this includes sending the body). A series appears at the first request that produces it, as in Micrometer |

- `method`: `GET`, `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD`, `OPTIONS`; any other method is `UNKNOWN`.
- `uri`: the route template, as registered (for example `/preview/image/{id}/{version}/{area}/thumbnail/`,
  `/health/live/`, `/internal/metrics`). A request that matches no route is `NOT_FOUND` when answered 404,
  `REDIRECTION` when answered 3xx, otherwise `UNKNOWN` (for example a 405 for a known path with another method). A
  redirect to the canonical form of a known route (trailing slash, cleaned path) keeps that route's template.
- `status`: the HTTP status code sent.
- `outcome`: `INFORMATIONAL` (1xx), `SUCCESS` (2xx), `REDIRECTION` (3xx), `CLIENT_ERROR` (4xx), `SERVER_ERROR`
  (5xx), otherwise `UNKNOWN`.
- `/internal/metrics` and the health routes are measured like any other route, as the Quarkus services do: the Consul
  check calls `GET /health/live/` every few seconds and Prometheus scrapes `/internal/metrics`.
- Buckets: 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120 seconds.

## Unexpected exceptions

| Metric | Labels | Counted when |
| ------ | ------ | ------------ |
| `carbonio_unexpected_exceptions_total` | `api`, `call`, `exception` | A failure nobody handled is turned into a server error. A series appears at its first occurrence (it is not created at startup) |

Same name and meaning as in the Quarkus services, counted once per failure at a decision point the code already has:

- `api=rest`:
  - a handler returned an error that is not an HTTP status error, and huma answered its generic 500 ("unexpected
    error occurred");
  - a handler panicked on the request goroutine: the middleware counts it and re-panics, so net/http keeps handling it
    as before (it logs the stack and drops the connection); the HTTP timer records the request as a 500 when nothing
    was written yet;
  - the shared render work of a GET (one goroutine serves every identical request in flight) panicked: every waiting
    request gets a 500, and the failure is counted once, not once per waiting request.
- `api=job` (preview only, see "Deviations"): a panic recovered in a background job of the video worker. `call` is
  `video_sweep` (the 15 s sweep), `video_job` (one generation attempt) or `video_cleanup` (the hourly cleanup).
- `call` for `api=rest` is `<METHOD> <route template>`, the same template as the `uri` label of
  `http_server_requests_seconds_*` (for example `GET /preview/document/{id}/{version}/`), or `UNKNOWN`.
- `exception` is the Go type of the innermost wrapped error (`%T` without the leading `*`, for example
  `runtime.boundsError` or `errors.errorString`), or the type of the panic value when it is not an error (for example
  `string`).
- Not counted, because they are handled: 400, 404, 415, 422, 424, the 502 of a storage or docs-editor failure, the 503
  of a caller that left or of an unavailable PDF renderer, the 202 of a video still generating, a body that could not be
  read (client side), `http.ErrAbortHandler`. Today no handler returns an error that is not an HTTP status error, so the
  first `rest` case only catches future bugs.
- The message and the stack are never exported: they are in the service log of the failure.

## Render pipeline

| Metric | Labels | Meaning |
| ------ | ------ | ------- |
| `carbonio_preview_render_seconds_*` | `kind`, `operation`, `outcome` | The CPU step of a preview, timed while it holds a render slot: the libvips resize or the PDFium slice or rasterization. The slot wait, the storage fetch and the docs-editor conversion are not included (see the slot and dependency meters) |

- `kind`: `image`, `pdf`, `document`, `video` (the vips resize of a stored video frame).
- `operation`: `preview`, `thumbnail`. GET (stored files, called by Files and WSC) and POST (uploaded bytes, called by
  the mailbox for attachments) are not separated here: the HTTP timer separates them by route.
- `outcome`: `success`, `failure` (the renderer rejected the input or was unavailable). A render abandoned because the caller left is not recorded.
- One request runs at most one CPU step; a request served from the cache, or that left while waiting, runs none.

## Cache

The in-memory cache keeps the output of every successful GET (POST outputs are never cached), with no TTL and a byte
budget (`cache-max-mb`).

| Metric | Labels | Meaning |
| ------ | ------ | ------- |
| `carbonio_preview_cache_requests_total` | `kind`, `operation`, `result` | GET preview requests that reached the cache. `result`: `hit` (served from the cache), `miss` (this request started the render), `shared` (joined a render already in flight for the same output). A request that left before reaching the cache is not counted |
| `carbonio_preview_cache_entries` | | Entries in the cache |
| `carbonio_preview_cache_bytes` | | Bytes held by the cache entries (output bodies only, not the bookkeeping) |
| `carbonio_preview_cache_capacity_bytes` | | Byte budget of the cache; 0 when the cache is disabled |
| `carbonio_preview_cache_evictions_total` | | Entries evicted to make room for a new one |

`kind` and `operation` as in the render pipeline. Hit ratio: `hit / (hit + miss + shared)`.

## CPU slots

Two pools bound CPU work only: `render` (libvips and PDFium, `image-document.max-concurrent-operations`) and `video`
(ffmpeg codec probe and first-frame extraction, `video.max-concurrent-extractions`). Waiting has no timeout of its own:
a caller waits until a slot frees up or it leaves.

| Metric | Labels | Meaning |
| ------ | ------ | ------- |
| `carbonio_preview_slot_wait_seconds_*` | `pool`, `outcome` | Time from asking for a slot to getting it (`outcome=acquired`, near 0 when a slot was free) or to giving up because the request or the job ended (`outcome=abandoned`) |
| `carbonio_preview_slots_in_use` | `pool` | Slots held now |
| `carbonio_preview_slots_capacity` | `pool` | Size of the pool |
| `carbonio_preview_slot_waiters` | `pool` | Callers waiting for a slot now |

## Video worker

| Metric | Labels | Meaning |
| ------ | ------ | ------- |
| `carbonio_preview_video_jobs_total` | `status` | Generation attempts of this instance by the outcome the attempt reached (a failed database update afterwards is only logged) |
| `carbonio_preview_video_ffmpeg_seconds_*` | `step`, `outcome` | One ffmpeg run on the downloaded source, under a video slot. `step`: `probe` (codec detection; skipped when the codec is already known), `extract` (first frame to JPEG; only for a supported codec). `outcome`: `success`, `failure` (including the 120 s extraction ceiling). An ffmpeg run killed because the service is stopping is not recorded |

| `status` | Meaning |
| -------- | ------- |
| `ready` | The frame was stored and the row marked READY |
| `unsupported` | The codec is not supported; the row is marked UNSUPPORTED |
| `render_error` | The probe or the extraction failed: the attempt is counted on the row, which goes back to PENDING or, at the last attempt, FAILED |
| `source_missing` | The source video is gone from the storage (404): the row is marked FAILED |
| `connectivity_error` | Downloading the source, writing the temp file or storing the frame failed: the row is deleted and the next request starts over |
| `interrupted` | The worker stopped (shutdown) during the attempt: the row goes back to PENDING without counting an attempt |

A panic during an attempt is not a `status`: it is counted by `carbonio_unexpected_exceptions_total{api="job",call="video_job"}`.

## Dependencies

| Metric | Labels | Meaning |
| ------ | ------ | ------- |
| `carbonio_preview_dependency_requests_seconds_*` | `dependency`, `operation`, `outcome` | Timer of the calls preview makes to another service, mirroring `carbonio_files_dependency_requests_seconds`. Timed until the response head arrived: reading the body is not included. `outcome`: `success`, `failure`. A call abandoned because the caller left or the service is stopping is not recorded; an inactivity timeout is a `failure` |

| `dependency` | `operation` | Call | `failure` when |
| ------------ | ----------- | ---- | ------------ |
| `storage` | `download` | Blob download from carbonio-storages (previews of stored files, video frames, video sources) | No answer, inactivity timeout, or any status other than 2xx/3xx (a 404 is a `failure`) |
| `storage` | `upload` | Store of a generated video frame | Same |
| `storage` | `delete` | Delete of a video frame | No answer or a status other than 2xx/3xx/404 (a 404 means already deleted) |
| `docs_editor` | `convert_pdf`, `convert_image` | One conversion request to carbonio-docs-editor (Collabora `convert-to`): `convert_pdf` for document previews, `convert_image` for document thumbnails. Collabora answers after converting, so this is the conversion time. A retried conversion counts each attempt | No answer, inactivity timeout or a status >= 400 (including the 503 that triggers a retry) |
| `powerstore` (Advanced) | `resolve` | Finding the mailbox server that holds the owner's blobs (memcached, then nginx lookup, with retries) | No address found |
| `powerstore` (Advanced) | `download`, `upload`, `delete` | The same calls as `storage`, to the PowerStore of that server | As for `storage` |

The Community edition exposes `storage` and `docs_editor`; the Advanced edition exposes `powerstore` and
`docs_editor` (it does not use carbonio-storages).

## Database pool

Present only while the video-preview database is connected (absent when no database is configured, or until the first
successful connection). Read from the pgx pool statistics when scraped.

| Metric | Labels | Meaning |
| ------ | ------ | ------- |
| `carbonio_preview_db_pool_connections` | `state` | Connections by state: `acquired` (in use), `idle`, `constructing` |
| `carbonio_preview_db_pool_max_connections` | | Maximum size of the pool (`database.db-pool-max-size`) |
| `carbonio_preview_db_pool_acquires_total` | | Successful connection acquisitions |
| `carbonio_preview_db_pool_acquire_seconds_total` | | Total time spent acquiring connections |
| `carbonio_preview_db_pool_empty_acquires_total` | | Acquisitions that had to wait because no idle connection was available |
| `carbonio_preview_db_pool_canceled_acquires_total` | | Acquisitions abandoned because their context ended |

## Usage gauges

Database-wide: every instance runs the same queries on the shared video-preview database and exports the same values,
so dashboards aggregate them with `max` across instances, never `sum`. The first refresh runs as soon as the database is
connected; while a gauge has never succeeded the refresh is retried after 30 s, 60 s, 120 s and so on, capped at the
refresh interval; afterwards every refresh interval. Each query runs in its own transaction with a 120 s statement
timeout. Without a configured database there are no usage gauges.

| Metric | Labels | Meaning |
| ------ | ------ | ------- |
| `carbonio_usage_preview_videos` | `status` | Video previews by status: `pending`, `generating`, `ready`, `unsupported`, `failed`. Every status exists, at 0 when empty. `pending` is the generation backlog at refresh time |
| `carbonio_usage_preview_videos_viewed_last7d` | | READY video previews generated or served in the last 7 days, to within a day: the last access is refreshed at most once a day |
| `carbonio_usage_refresh_errors_total` | `metric` | Failed refreshes of a usage gauge (`metric` is the dotted name, for example `carbonio.usage.preview.videos`), as in the Quarkus extension |
| `carbonio_usage_refresh_last_success_timestamp_seconds` | `metric` | Epoch seconds of the last successful refresh, 0 until the first one |

There is no usage gauge about images, PDFs or documents: preview keeps no record of them. How many previews were served,
by kind, comes from `http_server_requests_seconds_count` (routes `/preview/<kind>/...`). Thumbnails are requested by the
user interfaces on their own when a list or a folder is shown, so they measure browsing, not intent to open a file.

### Database cost

No index was added. `carbonio_usage_preview_videos` groups by `status`, the leading column of the three existing
indexes (`idx_video_preview_sweep`, `idx_video_preview_pending`, `idx_video_preview_cleanup`), and
`carbonio_usage_preview_videos_viewed_last7d` is a range on `idx_video_preview_cleanup (status, last_accessed_at)`.
The table holds one row per video version previewed, and the hourly cleanup deletes READY rows not accessed for 30
days.

## Go runtime and process

The standard collectors of the Prometheus Go client: `go_*` (goroutines, heap, GC, threads, `go_info`) and `process_*`
(`process_resident_memory_bytes`, the same name as the Quarkus process memory binder, `process_cpu_seconds_total`,
`process_open_fds`, `process_max_fds`, `process_start_time_seconds`, `process_virtual_memory_bytes`). libvips and PDFium
allocate outside the Go heap: watch `process_resident_memory_bytes` for the whole process.

## Deviations from the Quarkus services

- No `_max` on any timer; the HTTP timer has buckets instead.
- `carbonio_unexpected_exceptions_total{api="job"}`: the Quarkus extension documents only `rest` and `graphql`.
- The refresh interval is a Go duration (`1h`, `30m`, `90s`), not a Quarkus duration (`PT6H` is not accepted).
- The Go process collector names (`process_cpu_seconds_total`, `process_open_fds`) differ from Micrometer's
  (`process_cpu_usage`, `process_files_open_files`); `process_resident_memory_bytes` is the same.
