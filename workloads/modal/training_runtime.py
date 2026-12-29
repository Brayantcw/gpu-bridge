"""Shared contract for trusted, single-GPU training functions."""

import hashlib
import json
import re
import subprocess
import threading
from contextlib import contextmanager
from pathlib import Path
from uuid import UUID


def digest(path):
    if path.is_symlink() or not path.is_file():
        raise ValueError(f"Expected a regular file: {path.name}")
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def run_id(value):
    if str(UUID(value)) != value:
        raise ValueError("Expected a canonical job UID")
    return value


def file_name(value):
    if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9._-]{0,199}", value):
        raise ValueError("Expected a single file name")
    return value


@contextmanager
def telemetry():
    stop = threading.Event()

    def sample():
        while not stop.is_set():
            try:
                raw = subprocess.check_output(
                    ["nvidia-smi", "-i", "0", "--query-gpu=utilization.gpu,memory.used",
                     "--format=csv,noheader,nounits"],
                    stderr=subprocess.DEVNULL, timeout=2, text=True,
                )
                utilization, memory = map(int, raw.split(","))
                metrics = {"utilization": utilization, "memoryMiB": memory}
                print("GPU_BRIDGE_METRICS " + json.dumps(metrics, separators=(",", ":")), flush=True)
            except (OSError, ValueError, subprocess.SubprocessError):
                return
            stop.wait(5)

    worker = threading.Thread(target=sample, daemon=True)
    worker.start()
    try:
        yield
    finally:
        stop.set()
        worker.join(timeout=3)


def inventory(directory):
    files = {}
    for path in directory.iterdir():
        if path.name != "manifest.json":
            files[file_name(path.name)] = digest(path)
    if len(files) > 128:
        raise ValueError("Too many output files")
    return files


def seal_checkpoint(path, dataset):
    record = dict(run=path.parent.name, datasetSHA256=dataset, sha256=digest(path))
    with path.with_suffix(".json").open("x") as stream:
        json.dump(record, stream)


def latest_checkpoint(directory, dataset):
    # A killed write can leave a newer .pt without a matching completion record.
    for epoch in range(5, 0, -1):
        path = directory / f"epoch-{epoch}.pt"
        marker = path.with_suffix(".json")
        if marker.is_symlink() or not marker.is_file():
            continue
        if json.loads(marker.read_text()) != dict(
            run=directory.name, datasetSHA256=dataset, sha256=digest(path)
        ):
            raise ValueError("Corrupt checkpoint")
        return path
    raise ValueError("No complete checkpoint")


def previous_run(root, uid, dataset, package):
    directory = root / run_id(uid)
    manifest = directory / "manifest.json"
    if directory.is_symlink() or manifest.is_symlink():
        raise ValueError("Invalid prior run")
    if not manifest.is_file():
        if not package:
            latest_checkpoint(directory, dataset)
            return directory
        raise ValueError("No completed checkpoint manifest")
    record = json.loads(manifest.read_text())
    if (record["version"] != 1 or record["run"] != uid or record["datasetSHA256"] != dataset
            or record["packageSHA256"] != package or record["files"] != inventory(directory)):
        raise ValueError("Incompatible or corrupt prior run")
    return directory


def inputs(request, package, dataset, allowed, data, outputs):
    args = json.loads(request)
    run = run_id(args["run"])
    epochs = args["epochs"]
    parameters = args.get("parameters", {})
    if (args["sha256"] != dataset or args.get("packageSHA256", "") != package
            or type(epochs) is not int or not 1 <= epochs <= 5
            or not isinstance(parameters, dict)
            or any(k not in allowed or not isinstance(v, str) for k, v in parameters.items())):
        raise ValueError("Invalid training request")
    source = data / file_name(args.get("fileName") or dataset + ".npz")
    if digest(source) != dataset:
        raise ValueError("Dataset SHA-256 mismatch")
    previous = None
    if args.get("resumeRun"):
        previous = previous_run(outputs, args["resumeRun"], dataset, package)
    return run, source, epochs, parameters, previous


def verify(request, package, dataset, allowed):
    inputs(request, package, dataset, allowed, Path("/data"), Path("/outputs"))
    return "verified"


def execute(request, package, dataset, allowed, trainer, commit,
            data=Path("/data"), outputs=Path("/outputs")):
    run, source, epochs, parameters, previous = inputs(
        request, package, dataset, allowed, data, outputs
    )
    dest = outputs / run
    dest.mkdir()
    with telemetry():
        result = trainer(source, dest, epochs, parameters, previous, commit)
    model = file_name(result.pop("model"))
    if model in ("manifest.json", "metrics.json"):
        raise ValueError("Reserved model file name")
    result.update(epochs=epochs, sha256=digest(dest / model))
    with (dest / "metrics.json").open("x") as metrics:
        json.dump(result, metrics)
    manifest = dict(version=1, run=run, datasetSHA256=dataset, packageSHA256=package,
                    model=model, files=inventory(dest))
    path = dest / "manifest.json"
    with path.open("x") as stream:
        json.dump(manifest, stream, sort_keys=True)
    result["manifestSHA256"] = digest(path)
    commit()
    return json.dumps(result)
