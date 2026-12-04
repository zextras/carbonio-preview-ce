# Carbonio Preview CE

[![Contributors][contributors-badge]][contributors]
[![Activity][activity-badge]][activity]
[![License][license-badge]](COPYING)
[![Project][project-badge]][project]

Creates the previews and thumbnails of images, documents and videos shown in Carbonio. Community edition.

- Installation: [Carbonio CE guide](https://docs.zextras.com/carbonio-ce/html/install/toc.html)
- Configuration and API reference: [`docs/`](docs/)

## Logging

Logging is configured like the Java Carbonio services, with the same keys minus the `quarkus.` prefix. Set them in `/etc/carbonio/preview/config.properties`; each one can be overridden by an environment variable, which wins over the file. An invalid value stops the service at startup.

| Key | Default | Environment variable |
| --- | ------- | -------------------- |
| `log.level` | `INFO` | `PREVIEW_LOG_LEVEL` |
| `log.console.format` | `%d{yyyy-MM-dd HH:mm:ss,SSS} %-5p [%c] %s%n` | `PREVIEW_LOG_CONSOLE_FORMAT` |
| `log.file.enabled` | `false` | `PREVIEW_LOG_FILE_ENABLED` |
| `log.file.path` | `/var/log/carbonio/preview/preview.log` | `PREVIEW_LOG_FILE_PATH` |
| `log.file.format` | `%d{yyyy-MM-dd HH:mm:ss,SSS} %h %N[%i] %-5p [%c] %s%n` | `PREVIEW_LOG_FILE_FORMAT` |
| `log.file.rotation.max-file-size` | `10M` | `PREVIEW_LOG_FILE_ROTATION_MAX_FILE_SIZE` |
| `log.file.rotation.max-backup-index` | `5` | `PREVIEW_LOG_FILE_ROTATION_MAX_BACKUP_INDEX` |

- Levels (case-insensitive): `OFF`, `FATAL`, `ERROR`, `WARN`, `INFO`, `DEBUG`, `TRACE`, `ALL`; the older `warning` and `critical` (= `ERROR`) are still accepted.
- Formats support these conversions: `%d` or `%d{...}` (`yyyy`, `yy`, `MM`, `dd`, `HH`, `mm`, `ss`, `SSS`; `'...'` quotes literal text), `%p` level, `%c` calling package, `%s` and `%m` message with its attributes, `%h` short host name, `%H` host name, `%N` process name, `%i` pid, `%n` newline, `%%`; `%-5p` and `%5p` set a minimum width. Any other conversion is rejected at startup.
- The console output goes to stderr (`journalctl -u carbonio-preview`). The file is created with mode 0640, parent directories included, and appended to.
- When the file would exceed `log.file.rotation.max-file-size` (an integer with an optional `K`, `M`, `G` or `T` suffix), it is rotated to `preview.log.1`; older backups shift to `preview.log.2` ... `preview.log.N`, N being `max-backup-index`. With 0 backups the file is never rotated and keeps growing.

[contributors-badge]: https://img.shields.io/github/contributors/zextras/carbonio-preview-ce "Contributors"
[contributors]: https://github.com/zextras/carbonio-preview-ce/graphs/contributors "Contributors"
[activity-badge]: https://img.shields.io/github/commit-activity/m/zextras/carbonio-preview-ce "Activity"
[activity]: https://github.com/zextras/carbonio-preview-ce/pulse "Activity"
[license-badge]: https://img.shields.io/badge/license-AGPL--3.0--only-blue "License"
[project-badge]: https://img.shields.io/badge/project-carbonio-informational "Project Carbonio"
[project]: https://www.zextras.com/carbonio/ "Project Carbonio"
