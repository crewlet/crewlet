# Metrics

The engine exports OpenTelemetry metrics through the same `OTEL_*` environment
its traces use, because a company has one telemetry backend and two settings
would let you split signals across two of them where a correlation resolves on
neither:

| Variable | What it does |
|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | The collector. Metrics are posted to `<endpoint>/v1/metrics`. |
| `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | Overrides the base for metrics alone. |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `http/protobuf` (default) or `grpc`. |
| `OTEL_EXPORTER_OTLP_HEADERS` | Sent with every export — an API key, a tenant. |
| `OTEL_METRICS_EXPORTER` | `none` switches the export off and leaves traces on. |
| `OTEL_METRIC_EXPORT_INTERVAL` | Export period in milliseconds. Default 60000. |

**The provider is installed whether or not you are collecting.** Every
instrument exists either way, so no code path in the engine branches on
whether metrics are "on", and the numbers on `crewlet retention status` are
read from the same recorder a collector would be reading. With no endpoint set
the measurements are taken and not shipped.

**Every attribute below is a closed set.** No metric carries a task key, a
subject id, a page title or a node id as an attribute — the node is the
resource, set once — so the number of time series is bounded by this page
rather than by how much work your company has done.

<!-- crewlet reference metrics -->
The tables of histograms, gauges and counters are generated from the engine's
catalogue: see [Metrics](https://docs.crewlet.com/engine/next/reference/metrics/)
on the docs site, or run `crewlet reference metrics`.

## What is deliberately not here

**Rates.** Every counter is a monotonic total and your collector divides. A
rate computed in this process would be a rate over a window nobody chose,
disagreeing with the one on your dashboard.

**A `/metrics` route.** OTLP reaches Prometheus through the collector you
already run for traces. A second wire format would be a second thing to
authenticate on an API whose guard and whose exemptions are both load-bearing.

**Per-object series.** See the attribute rule above.
