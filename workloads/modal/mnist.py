"""Small GPUBridge training target. Only the public Keras MNIST archive is accepted."""

import hashlib
import json
from pathlib import Path
from uuid import UUID

import modal

SHA256 = "731c5ac602752760c8e48fbffcf8c3b850d9dc2a2aedcf2cc48468fc17b673d1"
app = modal.App("gpu-bridge-mnist-v1")
image = (
    modal.Image.debian_slim(python_version="3.12")
    .pip_install("torch==2.7.1", index_url="https://download.pytorch.org/whl/cu126")
    .pip_install("numpy==2.2.6")
)
data = modal.Volume.from_name("gpu-bridge-mnist-data-v1")
outputs = modal.Volume.from_name("gpu-bridge-mnist-models-v1")


@app.function(
    image=image,
    gpu="T4",
    volumes={"/data": data.with_mount_options(read_only=True), "/outputs": outputs},
    timeout=240,
    startup_timeout=60,
    retries=0,
    max_containers=1,
    min_containers=0,
    buffer_containers=0,
    scaledown_window=5,
    single_use_containers=True,
)
def train(request: str) -> str:
    args = json.loads(request)
    run = str(UUID(args["run"]))
    epochs = args["epochs"]
    if args["sha256"] != SHA256 or not 1 <= epochs <= 5:
        raise ValueError("Expected the verified MNIST archive and 1-5 epochs")
    print(f"MNIST run {run}: loading dataset", flush=True)
    import numpy as np
    import torch
    from torch import nn

    source = Path("/data") / f"{SHA256}.npz"
    if hashlib.sha256(source.read_bytes()).hexdigest() != SHA256:
        raise ValueError("MNIST archive checksum mismatch")
    dest = Path("/outputs") / run
    dest.mkdir(exist_ok=True)
    device = torch.cuda.get_device_name(0)
    torch.manual_seed(42)
    with np.load(source, allow_pickle=False) as archive:
        x = torch.from_numpy(archive["x_train"]).cuda().reshape(-1, 784).float() / 255
        y = torch.from_numpy(archive["y_train"]).cuda().long()
        test_x = torch.from_numpy(archive["x_test"]).cuda().reshape(-1, 784).float() / 255
        test_y = torch.from_numpy(archive["y_test"]).cuda().long()
    print(f"{device}: {len(x)} training, {len(test_x)} held out", flush=True)
    model = nn.Sequential(nn.Linear(784, 128), nn.ReLU(), nn.Linear(128, 10)).cuda()
    optimizer = torch.optim.Adam(model.parameters(), lr=0.001)
    for epoch in range(1, epochs + 1):
        total = 0.0
        for batch in torch.randperm(len(x), device="cuda").split(256):
            optimizer.zero_grad(set_to_none=True)
            loss = nn.functional.cross_entropy(model(x[batch]), y[batch])
            loss.backward()
            optimizer.step()
            total += loss.detach() * len(batch)
        torch.save(
            {"epoch": epoch, "model": model.state_dict(), "optimizer": optimizer.state_dict(),
             "cuda_rng": torch.cuda.get_rng_state()},
            dest / f"epoch-{epoch}.pt",
        )
        outputs.commit()
        print(f"Epoch {epoch}/{epochs} loss={total.item()/len(x):.4f} checkpoint saved", flush=True)

    with torch.no_grad():
        predictions = model(test_x).argmax(1)
        correct = int((predictions == test_y).sum().item())
    np.savez(
        dest / "model.npz",
        **{name: tensor.detach().cpu().numpy() for name, tensor in model.state_dict().items()},
    )
    digest = hashlib.sha256((dest / "model.npz").read_bytes()).hexdigest()
    result = dict(device=device, correct=correct, samples=len(test_y), epochs=epochs, sha256=digest)
    (dest / "metrics.json").write_text(json.dumps(result))
    outputs.commit()
    print(f"Test accuracy: {correct}/{len(test_y)} ({correct/len(test_y):.2%})", flush=True)
    return json.dumps(result)
