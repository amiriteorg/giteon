# ADR 0004: License

**2026-12-30. Accepted. The owner left the choice to the agent; no lawyer has looked at it.** Work package
GIT-001.

| Part | License |
|---|---|
| Everything not listed below | [AGPL-3.0-or-later](../../LICENSE) |
| `protocol/`, and later the command line and SDKs | [Apache-2.0](../../protocol/LICENSE) |

- AGPL: whoever runs a modified Giteon for others has to publish the changes.
- Apache-2.0 for what others build on. Over MIT for its patent grant.
- Hostile uses the same licenses, so the shared contract has one license on both sides. The file is outside
  `v1alpha1/`, because adding it there would change the approved digest.
- Apache-licensed folders must not import AGPL code.

The repository is public under these licenses. The owner can change them for later versions only.

What the current parts require:

| Part | License | Consequence |
|---|---|---|
| Forgejo 15 | GPL-3.0-or-later | Used as an unmodified image over HTTP. Publishing a modified version means publishing its source. |
| Traefik, quic-go, pgx | MIT | Keep the notices |
| jsonschema, yaml | Apache-2.0; MIT and Apache-2.0 | Keep the notices. Used in tests only. |
| PostgreSQL | PostgreSQL License | Keep the notice |
| Prometheus, Alertmanager, exporters | Apache-2.0 | Used as unmodified images |
| Grafana | AGPL-3.0 | Used as an unmodified image, with our dashboard loaded from a file |
