import json

import modal

app = modal.App("gpu-bridge-t4-v1")
image = modal.Image.debian_slim(python_version="3.12").pip_install(
    "torch==2.7.1", index_url="https://download.pytorch.org/whl/cu126"
)


@app.function(
    image=image,
    gpu="T4",
    timeout=60,
    startup_timeout=60,
    retries=0,
    max_containers=1,
    min_containers=0,
    buffer_containers=0,
    scaledown_window=5,
    single_use_containers=True,
)
def benchmark() -> str:
    import torch

    size = 2048
    matrix = torch.ones((size, size), device="cuda")
    start = torch.cuda.Event(enable_timing=True)
    end = torch.cuda.Event(enable_timing=True)
    torch.cuda.synchronize()
    start.record()
    result = matrix @ matrix
    end.record()
    end.synchronize()
    return json.dumps(
        {
            "device": torch.cuda.get_device_name(0),
            "computeMicros": max(1, round(start.elapsed_time(end) * 1000)),
            "correct": bool(torch.all(result == size).item()),
        }
    )
