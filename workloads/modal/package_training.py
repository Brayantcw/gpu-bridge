"""Offline packager. Never import or run the source being packaged."""

import argparse
import ast
import hashlib
import json
import re
from pathlib import Path
from tempfile import TemporaryDirectory


def package(source, output, name, data_volume, model_volume, dataset_sha256, parameters):
    if not re.fullmatch("[a-z][a-z0-9-]{0,43}-v[1-9][0-9]{0,5}", name):
        raise ValueError("Use a versioned name such as regression-v1")
    if data_volume == model_volume or not all(
        re.fullmatch("[a-z0-9][a-z0-9-]{0,62}", v) for v in (data_volume, model_volume)
    ):
        raise ValueError("Provide distinct approved data and model volumes")
    if not re.fullmatch("[0-9a-f]{64}", dataset_sha256):
        raise ValueError("Invalid dataset SHA-256")
    if (len(set(parameters)) != len(parameters) or len(parameters) > 24
            or any(not re.fullmatch("[a-zA-Z][a-zA-Z0-9_]{0,31}", key) for key in parameters)):
        raise ValueError("Invalid or duplicate parameter")
    if output.is_symlink() or output.exists() or source.is_symlink() or not source.is_dir():
        raise ValueError("Expected a source directory and a new output path")

    root = Path(__file__).parent
    files = {"training_runtime.py": (root / "training_runtime.py").read_bytes()}
    for path in sorted(source.iterdir()):
        if (path.is_symlink() or not path.is_file()
                or not re.fullmatch("[a-z_][a-z0-9_]*\\.py", path.name)):
            raise ValueError(f"Only flat Python source packages are supported: {path.name}")
        content = path.read_bytes()
        tree = ast.parse(content, filename=str(path))
        if path.name == "__init__.py" and not any(
            isinstance(node, ast.FunctionDef) and node.name == "fit" for node in tree.body
        ):
            raise ValueError("Define fit in __init__.py")
        files[f"reviewed/{path.name}"] = content
    if "reviewed/__init__.py" not in files:
        raise ValueError("Missing __init__.py")

    template = (root / "training_app.py.in").read_bytes()
    hashes = {key: hashlib.sha256(value).hexdigest() for key, value in files.items()}
    policy = dict(dataVolume=data_volume, modelVolume=model_volume,
                  datasetSHA256=dataset_sha256, allowedParameters=sorted(parameters))
    release = dict(name=name, policy=policy, files=hashes)
    digest = hashlib.sha256(template + json.dumps(release, sort_keys=True).encode()).hexdigest()
    policy["packageSHA256"] = digest
    release["app"] = f"{name}-{digest[:10]}"
    files["app.py"] = template.replace(b"__RELEASE__", repr(release).encode())
    target = dict(app=release["app"], function="train", resultFormat="training", training=policy)
    workload = dict(apiVersion="bridge.brayanto.dev/v1alpha1", kind="GPUWorkload",
                    metadata=dict(name=name),
                    spec=dict(provider="modal", gpuType="T4", maxTimeoutSeconds=360, modal=target))
    files["workload.json"] = (json.dumps(workload, indent=2) + "\n").encode()
    with TemporaryDirectory(dir=output.parent) as staging:
        bundle = Path(staging) / "bundle"
        (bundle / "reviewed").mkdir(parents=True)
        for key, content in files.items():
            (bundle / key).write_bytes(content)
        bundle.rename(output)
    print(f"Package SHA-256: {digest}\nPrepared {output}; review, deploy and pin the Modal version before registration.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("source", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("--name", required=True)
    parser.add_argument("--data-volume", required=True)
    parser.add_argument("--model-volume", required=True)
    parser.add_argument("--dataset-sha256", required=True)
    parser.add_argument("--parameter", dest="parameters", action="append", default=[])
    try:
        package(**vars(parser.parse_args()))
    except (OSError, SyntaxError, ValueError) as error:
        parser.error(str(error))
