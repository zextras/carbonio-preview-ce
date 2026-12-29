# Default Configuration

## Sidecar Config

Overridable by `/etc/zextras/service-discover/carbonio-preview.env`, one `KEY=value` per line.
Invalid values are ignored and the default is used.
The service-discover hcl is generated from a packaged template by `carbonio-preview setup`, which applies the changes: do not edit the hcl by hand.

| Key | Default | Description |
| --- | ------- | ----------- |
| `CHECK_TIMEOUT` | `1s` | Timeout of the Consul health check |
| `CHECK_INTERVAL` | `5s` | Interval between two Consul health checks |

## Logging Config

Logs are visible by default with `journalctl -u carbonio-preview`.

Overridable by `/etc/carbonio/preview/config.properties`

| Key | Default | Description |
| --- | ------- | ----------- |
| `log.level` | `INFO` | Root log level: OFF, FATAL, ERROR, WARN, INFO, DEBUG, TRACE or ALL |
| `log.console.format` | `%d{yyyy-MM-dd HH:mm:ss,SSS} %-5p [%c] %s%n` | Format of the console lines (journald); %d{...} sets the date and time; supported: %d, %p, %c, %s, %m, %h, %H, %N, %i, %n, %% |
| `log.file.enabled` | `false` | Enables the log file |
| `log.file.path` | `/var/log/carbonio/preview/preview.log` | Path of the log file; must be writable by the user the service runs as |
| `log.file.format` | `%d{yyyy-MM-dd HH:mm:ss,SSS} %h %N[%i] %-5p [%c] %s%n` | Format of the log file lines; %d{...} sets the date and time; supported: %d, %p, %c, %s, %m, %h, %H, %N, %i, %n, %% |
| `log.file.rotation.max-file-size` | `10M` | Size at which the log file is rotated |
| `log.file.rotation.max-backup-index` | `5` | Number of rotated log files kept |

## Networking Config

Overridable by `/etc/carbonio/preview/config.properties`

| Key | Default | Description |
| --- | ------- | ----------- |
| `carbonio.docs-editor.host` | `127.78.0.6` | Host of the carbonio-docs-editor upstream (sidecar) |
| `carbonio.docs-editor.port` | `20001` | Port of the carbonio-docs-editor upstream (sidecar) |
| `carbonio.docs-editor.protocol` | `http` | Protocol of the carbonio-docs-editor upstream (sidecar): http or https |
| `carbonio.metrics.usage.refresh-interval` | `1h` | Interval between two refreshes of the usage gauges (carbonio_usage_preview_*), which query the video-preview database. A Go duration such as 1h, 30m or 90s, at least 1s |
| `carbonio.postgresql.host` | `127.78.0.6` | Host of the PostgreSQL upstream (sidecar) |
| `carbonio.postgresql.port` | `20003` | Port of the PostgreSQL upstream (sidecar) |
| `carbonio.service-discover.host` | `127.0.0.1` | Host of the local Consul agent |
| `carbonio.service-discover.port` | `8500` | HTTP port of the local Consul agent |
| `carbonio.service.host` | `127.78.0.6` | Address the HTTP server of the service binds to |
| `carbonio.service.port` | `10000` | Port the HTTP server of the service listens on |
| `carbonio.storages.host` | `127.78.0.6` | Host of the carbonio-storages upstream (sidecar) |
| `carbonio.storages.port` | `20000` | Port of the carbonio-storages upstream (sidecar) |
| `carbonio.storages.protocol` | `http` | Protocol of the carbonio-storages upstream (sidecar): http or https |

## Application Config

Overridable by Consul KV

| Key | Default | If not set | Description |
| --- | ------- | ---------- | ----------- |
| `carbonio-preview/cache-max-mb` | `256` |  | Size of the rendered-output cache shared by all preview types (image, PDF, document, video), in MiB; 0 disables it |
| `carbonio-preview/database/credentials/db-name` | *(not set)* | Startup fails; always set by the database bootstrap | Name of the PostgreSQL database |
| `carbonio-preview/database/credentials/db-password` | *(not set)* | Startup fails; always set by the database bootstrap | Password of the PostgreSQL user |
| `carbonio-preview/database/credentials/db-username` | *(not set)* | Startup fails; always set by the database bootstrap | Name of the PostgreSQL user |
| `carbonio-preview/database/db-pool-max-lifetime` | `600000` |  | Max lifetime of a pooled connection, in milliseconds |
| `carbonio-preview/database/db-pool-max-size` | `10` |  | Max connections in the database pool |
| `carbonio-preview/database/db-pool-min-size` | `2` |  | Min connections kept open in the database pool |
| `carbonio-preview/document/conversion-timeout-seconds` | `15` |  | Max silence while converting a document with Collabora, in seconds; upload and download do not count while data flows |
| `carbonio-preview/document/enable-preview` | `true` |  | Enables the full-page document preview |
| `carbonio-preview/document/enable-thumbnail` | `false` |  | Enables document thumbnail generation |
| `carbonio-preview/document/subprocess-pool-size` | *(not set)* | Number of CPUs | Number of PDFium helper subprocesses used for PDF and document rendering; a render takes one after passing image-document/max-concurrent-operations |
| `carbonio-preview/image-document/fetch-timeout-seconds` | `30` |  | Inactivity window of carbonio-storages transfers (fetch, upload, delete), in seconds; a transfer fails after this long without data; also the upload-body inactivity window and the HTTP server header and idle-connection timeout |
| `carbonio-preview/image-document/max-concurrent-operations` | *(not set)* | Number of CPUs | Max render operations (image, PDF, document and the resize of video previews) running at the same time; only CPU work takes a slot: storage transfers, uploads and document conversions do not; video frame extraction is bounded separately |
| `carbonio-preview/video/max-attempts` | `3` |  | Max generation attempts before a video job is marked FAILED |
| `carbonio-preview/video/max-concurrent-extractions` | *(not set)* | Number of CPUs | Max video first-frame extractions (ffmpeg probe and decode, one ffmpeg subprocess each) running at the same time; source downloads and frame uploads take no slot |
| `carbonio-preview/video/poll-interval-seconds` | `15` |  | Interval at which the background video worker looks for pending jobs, in seconds |
| `carbonio-preview/video/stuck-generation-timeout-seconds` | `900` |  | Time after which a generation still in GENERATING state is treated as crashed and reclaimed, in seconds |

