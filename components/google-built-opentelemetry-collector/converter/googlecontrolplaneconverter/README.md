# Google Control Plane Configuration Converter

The `googlecontrolplane` converter allows enabling the `googlecontrolplane:` configuration provider from a top-level `googlecontrolplane:` key inside a Collector `config.yaml` file rather than passing a separate `--config=googlecontrolplane:...` CLI flag.

## Configuration

Reference a `googlecontrolplane:` URI using standard confmap `${...}` expansion at the top level of `config.yaml`:

```yaml
googlecontrolplane: ${googlecontrolplane:xds://controlplane.googleapis.com?gcp.fleet_id=${env:FLEET_ID}}

receivers:
  otlp/local:
    protocols:
      grpc:
        endpoint: 127.0.0.1:4317

service:
  pipelines:
    logs/googlecontrolplane:
      receivers: [otlp/local]
```

## Behavior

- When the top-level `googlecontrolplane:` key is absent, the converter is a no-op.
- When set to `null` or `{}`, the converter removes the key and performs a no-op (allowing a secondary `--config` overlay file to disable control plane activation with `googlecontrolplane: null`).
- When set to a non-map value (for example, an unexpanded URI string missing `${...}`) or a map containing keys outside standard Collector top-level sections (`receivers`, `processors`, `exporters`, `connectors`, `extensions`, `service`), the converter returns an error.
- Otherwise, the converter removes the `googlecontrolplane` key, merges the expanded control plane configuration as the base, and overlays the remaining local `config.yaml` on top (matching `--config=googlecontrolplane:... --config=config.yaml`). Because `googlecontrolplaneprovider.Retrieve` runs during confmap expansion, `confmap.enableMergeAppendOption` and live policy reloads via `Resolver.Watch()` work natively.
