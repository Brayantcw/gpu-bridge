# GPUBridge diagrams

Open an `.rdraw` file in RustyDraw to move components or edit arrows. The
SVG previews render directly on GitHub.

| View | Editable diagram | Architecture spec |
| --- | --- | --- |
| [Kubernetes and Modal](architecture.svg) | [architecture.rdraw](architecture.rdraw) | [JSON](architecture.json) |
| [Training, storage and resume](training.svg) | [training.rdraw](training.rdraw) | [JSON](training.json) |
| [Logs and GPU metrics](logs.svg) | [logs.rdraw](logs.rdraw) | [JSON](logs.json) |

To regenerate from a spec, run the following from this directory with
RustyDraw on your `PATH`. Change `name` to `training` or `logs` for the
other views.

```sh
name=architecture
rustydraw validate < "$name.json" &&
  rustydraw generate < "$name.json" > "$name.rdraw" &&
  rustydraw svg < "$name.json" > "$name.svg"
```

Regeneration replaces manual layout changes. If you edit the `.rdraw`
directly, export its SVG from the editor instead.
