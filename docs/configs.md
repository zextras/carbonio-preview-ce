<!--
SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>

SPDX-License-Identifier: AGPL-3.0-only
-->

# Default Configuration

## Sidecar Config

Overridable by `/etc/zextras/service-discover/carbonio-preview.env`, one `KEY=value` per line.
Invalid values are ignored and the default is used.
The service-discover hcl is generated from a packaged template by `carbonio-preview setup`, which applies the changes: do not edit the hcl by hand.

| Key | Default | Description |
| --- | ------- | ----------- |
| `CHECK_TIMEOUT` | `1s` | Timeout of the Consul health check |
| `CHECK_INTERVAL` | `5s` | Interval between two Consul health checks |

## Networking Config

Overridable by `/etc/carbonio/preview/config.properties`

Keys are written without the `networking-config.` prefix.

| Key | Default | Description |
| --- | ------- | ----------- |
| `carbonio.docs-editor.host` | `127.78.0.6` | Hostname or IP of the carbonio-docs-editor service. |
| `carbonio.docs-editor.port` | `20001` | Port of the carbonio-docs-editor service. |
| `carbonio.docs-editor.protocol` | `http` | Protocol (http/https) used to reach carbonio-docs-editor. |
| `carbonio.postgresql.host` | `127.78.0.6` | Hostname or IP of the carbonio-preview-db PostgreSQL service (via Consul mesh upstream, default port 20003). |
| `carbonio.postgresql.port` | `20003` | Port of the carbonio-preview-db PostgreSQL service (Consul mesh upstream; 20003 avoids collision with carbonio-storages on 20000). |
| `carbonio.service-discover.host` | `127.0.0.1` | Hostname or IP of the Consul service-discovery agent. |
| `carbonio.service-discover.port` | `8500` | HTTP port of the Consul service-discovery agent. |
| `carbonio.service.host` | `127.78.0.6` | Listen address of the carbonio-preview service itself. |
| `carbonio.service.port` | `10000` | Listen port of the carbonio-preview service itself. |
| `carbonio.storages.host` | `127.78.0.6` | Hostname or IP of the carbonio-storages service. |
| `carbonio.storages.port` | `20000` | Port of the carbonio-storages service. |
| `carbonio.storages.protocol` | `http` | Protocol (http/https) used to reach carbonio-storages. |

### Other keys in `/etc/carbonio/preview/config.properties`

Environment variables still win over this file. A restart is needed.

Keys that cannot be applied are ignored, with a warning in the journal: blank values, keys not declared in this document, keys written with the `networking-config.` prefix and Consul KV keys (see Application Config).

#### Logging

| Key | Default | Description |
| --- | ------- | ----------- |
| `log.level` | `INFO` | Log level: debug, info, warn (or warning), error or critical (case-insensitive; critical is logged as error). An invalid value stops the service at startup, whether it comes from config.properties or from PREVIEW_LOG_LEVEL. |

The environment variable `PREVIEW_LOG_LEVEL` takes precedence over `log.level`. An invalid value stops the service at startup, whichever of the two it comes from; only the value that wins is checked.

Logs go to stderr and are collected by journald: `journalctl -u carbonio-preview`.

To set the level through the environment variable instead, create a separately named systemd drop-in, `/etc/systemd/system/carbonio-preview.service.d/90-logging.conf`:

```ini
[Service]
Environment=PREVIEW_LOG_LEVEL=DEBUG
```

Then run `systemctl daemon-reload` and restart the service. Do not use `override.conf`: setup rewrites it.

## Application Config

Overridable by Consul KV

| Key | Default | If not set | Description |
| --- | ------- | ---------- | ----------- |
| `carbonio-preview/cache-max-mb` | `256` |  | Size budget (MiB) of the global rendered-output cache shared by all preview types (image, PDF, document, video); 0 disables it. |
| `carbonio-preview/database/credentials/db-name` | *(not set)* | Crashes; but always set by database bootstrap | PostgreSQL database name. Read from Consul KV; set by carbonio-preview-db-bootstrap. |
| `carbonio-preview/database/credentials/db-password` | *(not set)* | Crashes; but always set by database bootstrap | PostgreSQL password. Read from Consul KV; set by carbonio-preview-db-bootstrap. |
| `carbonio-preview/database/credentials/db-username` | *(not set)* | Crashes; but always set by database bootstrap | PostgreSQL username. Read from Consul KV; set by carbonio-preview-db-bootstrap. |
| `carbonio-preview/database/db-pool-max-lifetime` | `600000` |  | Maximum lifetime (milliseconds) before a pooled PostgreSQL connection is recycled. |
| `carbonio-preview/database/db-pool-max-size` | `10` |  | Maximum size of the PostgreSQL (pgx) connection pool. |
| `carbonio-preview/database/db-pool-min-size` | `2` |  | Minimum size of the PostgreSQL (pgx) connection pool. |
| `carbonio-preview/document/conversion-timeout-seconds` | `15` |  | Maximum silence (seconds) while converting a document with Collabora; upload and download do not count while data flows. |
| `carbonio-preview/document/enable-preview` | `true` |  | Whether full-page document preview is enabled. |
| `carbonio-preview/document/enable-thumbnail` | `false` |  | Whether document thumbnail generation is enabled. |
| `carbonio-preview/document/subprocess-pool-size` | *(not set)* | Defaults to the number of CPUs | Number of PDFium helper OS subprocesses used for PDF/document rendering; a render acquires one after passing image-document/max-concurrent-operations. Default: CPU count. |
| `carbonio-preview/image-document/fetch-timeout-seconds` | `30` |  | Inactivity window (seconds) for carbonio-storages transfers (fetch, upload, delete): a transfer fails after this many seconds without data. Also the upload-body inactivity window and the HTTP server's header and idle-connection timeout. |
| `carbonio-preview/image-document/max-concurrent-operations` | *(not set)* | Defaults to the number of CPUs | Maximum number of render operations (image, PDF, document and the resize of video previews) running at the same time. Only CPU work counts: storage transfers, uploads and document conversions take no slot. Video frame extraction is bounded separately. Default: CPU count. |
| `carbonio-preview/video/max-attempts` | `3` |  | Maximum generation attempts before a video job is marked FAILED. |
| `carbonio-preview/video/max-concurrent-extractions` | *(not set)* | Defaults to the number of CPUs | Maximum number of video first-frame extractions (ffmpeg probe and decode, each an ffmpeg subprocess) running at the same time. Source downloads and frame uploads take no slot. Default: CPU count. |
| `carbonio-preview/video/poll-interval-seconds` | `15` |  | Interval (seconds) at which the background video worker sweeps for pending jobs. |
| `carbonio-preview/video/stuck-generation-timeout-seconds` | `900` |  | A generation left in GENERATING state longer than this (seconds) is treated as crashed and reclaimed. |

