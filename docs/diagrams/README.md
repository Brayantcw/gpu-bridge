# GPUBridge diagrams

Open an `.rdraw` file in RustyDraw to move components or edit arrows. The
SVG previews render directly on GitHub.

| View | Editable diagram | Architecture spec |
| --- | --- | --- |
| [Kubernetes and Modal](architecture.svg) | [architecture.rdraw](architecture.rdraw) | [JSON](architecture.json) |
| [Training, storage and resume](training.svg) | [training.rdraw](training.rdraw) | [JSON](training.json) |
| [Logs and GPU metrics](logs.svg) | [logs.rdraw](logs.rdraw) | [JSON](logs.json) |

The diagrams embed [official Kubernetes icons](https://github.com/kubernetes/community/tree/master/icons)
(Apache-2.0) from RustyDraw's Kubernetes pack. The CRD symbol identifies
GPUBridge custom resources, not built-in Kubernetes Jobs or ResourceQuotas.
Admission and execution are workers in one deployment, not separate pods.

To regenerate all views, download the Kubernetes pack in RustyDraw, put
`rustydraw` on your `PATH` (or set `RUSTYDRAW_BIN`), and run from this
directory with Python 3.10+. Set `RUSTYDRAW_K8S` to override the default
macOS pack directory.

```sh
python3 render.py
```

Regeneration replaces manual layout changes. If you edit the `.rdraw`
directly, export its SVG from the editor instead.
