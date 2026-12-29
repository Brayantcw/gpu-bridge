import time

import modal

app = modal.App("gpu-bridge-progress-v1")
image = modal.Image.debian_slim(python_version="3.12").pip_install(
    "torch==2.7.1", index_url="https://download.pytorch.org/whl/cu126"
)


@app.function(
    image=image,
    gpu="T4",
    timeout=240,
    startup_timeout=60,
    retries=0,
    max_containers=1,
    min_containers=0,
    buffer_containers=0,
    scaledown_window=5,
    single_use_containers=True,
)
def progress():
    print("Starting Python; loading PyTorch", flush=True)
    import torch

    device = torch.cuda.get_device_name(0)
    print(f"Ready: {device}. Running 36 CUDA checks at five-second intervals.", flush=True)
    matrix = torch.ones((2048, 2048), device="cuda")
    start = time.monotonic()
    for step in range(1, 37):
        time.sleep(max(0, start + step * 5 - time.monotonic()))
        result = matrix @ matrix
        if not torch.all(result == 2048).item():
            raise RuntimeError(f"Incorrect matrix product at step {step}")
        print(f"{device} | step {step:02}/36 | {step / 36:.0%} | CUDA result OK", flush=True)
    print("All 36 CUDA checks passed", flush=True)
