# Attribution

## Material this skill builds on

The logging workflow, the Ops Agent reference table and the Ops Agent → GBOC
mapping rules in this skill are derived from the `gboc-3p-app-log-config` skill
written by Francisco Valente.

| | |
| --- | --- |
| Source | <https://github.com/franciscovalentecastro/skills/tree/75749a63a9b496a33706a1cd8a4ad3e2c3137685/skills/cloud/gboc-3p-app-log-config> |
| Branch | `fcovalente-gboc-3p-telemetry-skill` |
| Commit | `75749a63a9b496a33706a1cd8a4ad3e2c3137685` (2026-07-23), "Add `gboc-3p-app-log-config` skill and references." |
| Author | Francisco Valente |
| Files | `SKILL.md`, `references/ops-agent-references.md`, `references/ops-agent-to-gboc-mapping.md` |
| Licence | Apache License 2.0, per the `LICENSE` file at the root of that repository |

The three source files carry no copyright or licence notice of their own, and
the source repository has no `NOTICE` file, so there are no notices to carry
over beyond this attribution. This repository is also licensed under the Apache
License 2.0 (see the root `LICENSE`).

## What was changed

As required by section 4(b) of the Apache License 2.0, the derived files state
that they were changed. In summary:

| File here | Derived from | Changes |
| --- | --- | --- |
| [SKILL.md](SKILL.md) | `SKILL.md` | Renamed and widened from logs to logs and metrics. The four links to a sibling `generate-gboc-log-config` skill, which is not published at the source, were replaced by steps and references inside this skill. Added ground rules, the metrics and deployment steps, the file index and the status section. The logging workflow and most of the gotchas are retained. |
| [references/ops-agent-references.md](references/ops-agent-references.md) | `references/ops-agent-references.md` | App table retained. Corrected the MySQL golden entry, noted the tool-specific fetch tip, added a metrics section and the date the links were checked. |
| [references/ops-agent-to-gboc-mapping.md](references/ops-agent-to-gboc-mapping.md) | `references/ops-agent-to-gboc-mapping.md` | Rules and the worked Nginx example retained. Added a clearly marked section of rules that came out of the parity tests (multiline, unparsed lines, labels, several log names in one config). |

## New material

Everything else in this skill is new: [references/jmx-metrics.md](references/jmx-metrics.md),
[references/deploy-and-validate.md](references/deploy-and-validate.md),
[references/compatibility-and-limitations.md](references/compatibility-and-limitations.md)
and the files under [examples/](examples/).
The `nginx_access` part of [examples/nginx.yaml](examples/nginx.yaml) follows the
worked example in the mapping reference.

## Third-party software referenced, not included

-   **OpenTelemetry JMX Metric Scraper** (`opentelemetry-jmx-scraper.jar`, from
    <https://github.com/open-telemetry/opentelemetry-java-contrib>, Apache
    License 2.0). [jmx-metrics.md](references/jmx-metrics.md) gives the
    commands to download a pinned release and verify its checksum. The jar is
    not part of this repository.
-   **Ops Agent** source (<https://github.com/GoogleCloudPlatform/ops-agent>,
    Apache License 2.0). The log regexes, type casts and severity maps in the
    examples are translated from its `apps/` directory.
