"""Render RustyDraw specs with native, embedded Kubernetes pack icons."""

import base64
import json
import os
from pathlib import Path
import subprocess
import xml.etree.ElementTree as ET

ROOT = Path(__file__).parent
DRAW = os.getenv("RUSTYDRAW_BIN", "rustydraw")
PACK = Path(os.getenv("RUSTYDRAW_K8S", Path.home() / "Library/Application Support/RustyDraw/packs/Kubernetes"))
CRD = "Cluster/Custom Resource Definition"
ICONS = {
    "architecture": {
        "job": CRD, "quota": CRD, "workload": CRD, "dataset": CRD,
        "ledger": "Config & Storage/ConfigMap",
    },
    "training": {"job": CRD, "resume": CRD},
    "logs": {"status": CRD, "controller": "Workloads/Deployment", "pod": "Workloads/Pod"},
}
SVG = "http://www.w3.org/2000/svg"
ET.register_namespace("", SVG)


def draw(command, data):
    return subprocess.check_output([DRAW, command], input=json.dumps(data).encode())


def render(name, icons):
    spec = json.loads((ROOT / f"{name}.json").read_text())
    draw("validate", spec)
    doc = json.loads(draw("generate", spec))
    svg = ET.fromstring(draw("svg", spec))
    shapes = {s["id"]: s for s in doc["shapes"]}
    elements = list(svg)
    for index, node in enumerate(spec["nodes"], 1):
        if node["id"] not in icons:
            continue
        shape = shapes[index]
        assert shape["label"] == node["label"]
        key = icons[node["id"]]
        data = (PACK / f"{key}.svg").read_bytes()
        uri = "data:image/svg+xml;base64," + base64.b64encode(data).decode()
        doc["assets"][key] = uri
        x, y = shape["pos"]
        width, height = shape["size"]
        shape.update(kind="Icon", icon=key, pos=[x + (width-height)/2, y], size=[height, height])

        # RustyDraw's CLI only exports the original spec. Replace the component
        # outline and badge with the same asset and caption used in the editor.
        label = next(t for t in svg.findall(f"{{{SVG}}}text") if t.text == shape["label"])
        end = elements.index(label)
        start = end - (4 if node["kind"] == "Database" else 3)
        assert elements[start].tag in (f"{{{SVG}}}rect", f"{{{SVG}}}path")
        for element in elements[start:end]:
            svg.remove(element)
        image = ET.Element(f"{{{SVG}}}image", x=str(shape["pos"][0]), y=str(y),
                           width=str(height), height=str(height), href=uri)
        image.tail = "\n"
        svg.insert(list(svg).index(label), image)
        label.set("x", str(x + width/2))
        label.set("y", str(y + height + 12.6))
        # Retain the original elbow routes, extending horizontal ports to
        # the narrower icon and starting downward edges below its caption.
        for edge, line in zip(spec["edges"], svg.findall(f"{{{SVG}}}polyline"), strict=True):
            points = [list(map(float, p.split(","))) for p in line.get("points").split()]
            if name == "logs" and edge["from"] == node["id"] and edge["to"] == "metrics":
                # Leave below the caption so the metrics path doesn't cover
                # the incoming log arrow on the controller's right port.
                points[0] = [x + width/2 + 14, y + height + 28]
                points[1][1] = points[0][1]
            elif edge["from"] == node["id"]:
                if points[0][1] == points[1][1]:
                    side = 1 if points[0][0] > x + width else -1
                    points[0][0] = x + width/2 + side * (height/2 + 4)
                elif points[0][1] > y + height:
                    points[0][1] += 22.4
            if edge["to"] == node["id"] and points[-1][1] == points[-2][1]:
                dx = (width-height)/2 * (1 if points[-1][0] < x else -1)
                points[-1][0] += dx
                elements[elements.index(line)+1].set("transform", f"translate({dx},0)")
            line.set("points", " ".join(f"{a:g},{b:g}" for a, b in points))

    # Round-trip through RustyDraw's native document reader before publishing.
    native = draw("edit", {"document": doc, "operations": []})
    (ROOT / f"{name}.rdraw").write_bytes(native.rstrip() + b"\n")
    (ROOT / f"{name}.svg").write_bytes(ET.tostring(svg, encoding="utf-8") + b"\n")


if __name__ == "__main__":
    for diagram, mapping in ICONS.items():
        render(diagram, mapping)
