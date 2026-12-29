"""Small GPUBridge training target. Only the public Keras MNIST archive is accepted."""

import modal

SHA256 = "731c5ac602752760c8e48fbffcf8c3b850d9dc2a2aedcf2cc48468fc17b673d1"
app = modal.App("gpu-bridge-mnist-v1")
image = (
    modal.Image.debian_slim(python_version="3.12")
    .pip_install("torch==2.7.1", index_url="https://download.pytorch.org/whl/cu126")
    .pip_install("numpy==2.2.6")
    .add_local_python_source("training_runtime")
)
data = modal.Volume.from_name("gpu-bridge-mnist-data-v1")
outputs = modal.Volume.from_name("gpu-bridge-mnist-models-v1")


@app.function(
    image=modal.Image.debian_slim(python_version="3.12").add_local_python_source("training_runtime"),
    volumes={"/data": data.with_mount_options(read_only=True),
             "/outputs": outputs.with_mount_options(read_only=True)},
    timeout=45, retries=0, single_use_containers=True,
)
def verify_inputs(request: str) -> str:
    from training_runtime import verify

    return verify(request, "", SHA256, ())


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
    from training_runtime import execute

    return execute(request, "", SHA256, (), fit, outputs.commit)


def fit(source, dest, epochs, parameters, previous, commit):
    import numpy as np
    import torch
    from torch import nn
    from training_runtime import latest_checkpoint, seal_checkpoint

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
    start = 1
    if previous:
        checkpoint = latest_checkpoint(previous, SHA256)
        state = torch.load(checkpoint, map_location="cpu", weights_only=True)
        start = state["epoch"] + 1
        if start > epochs or checkpoint.name != f"epoch-{start-1}.pt":
            raise ValueError("Choose a larger target epoch count than the prior run")
        model.load_state_dict(state["model"])
        optimizer.load_state_dict(state["optimizer"])
        torch.cuda.set_rng_state(state["cuda_rng"])
    for epoch in range(start, epochs + 1):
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
        seal_checkpoint(dest / f"epoch-{epoch}.pt", SHA256)
        commit()
        print(f"Epoch {epoch}/{epochs} loss={total.item()/len(x):.4f} checkpoint saved", flush=True)

    with torch.no_grad():
        predictions = model(test_x).argmax(1)
        correct = int((predictions == test_y).sum().item())
    np.savez(
        dest / "model.npz",
        **{name: tensor.detach().cpu().numpy() for name, tensor in model.state_dict().items()},
    )
    print(f"Test accuracy: {correct}/{len(test_y)} ({correct/len(test_y):.2%})", flush=True)
    return dict(device=device, correct=correct, samples=len(test_y), model="model.npz")
