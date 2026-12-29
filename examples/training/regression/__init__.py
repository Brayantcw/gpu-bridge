"""Example reviewed package for a small two-column x,y CSV (no header)."""


def fit(source, dest, epochs, parameters, previous, commit):
    import numpy as np
    import torch

    rate = float(parameters.get("learning_rate", "0.01"))
    if not 0 < rate <= 0.1:
        raise ValueError("learning_rate must be in (0, 0.1]")
    if source.stat().st_size > 1024 * 1024:
        raise ValueError("Expected a small CSV")
    values = np.loadtxt(source, delimiter=",", dtype=np.float32, ndmin=2)
    if values.shape[1] != 2 or not np.isfinite(values).all():
        raise ValueError("Expected finite x,y pairs")
    x, y = torch.from_numpy(values).cuda().split(1, dim=1)
    torch.manual_seed(42)
    model = torch.nn.Linear(1, 1).cuda()
    optimizer = torch.optim.SGD(model.parameters(), lr=rate)
    start = 1
    if previous:
        state = torch.load(previous / "checkpoint.pt", map_location="cpu", weights_only=True)
        model.load_state_dict(state["model"])
        start = state["epoch"] + 1
        if start > epochs:
            raise ValueError("Increase target epochs to resume")
    for epoch in range(start, epochs + 1):
        optimizer.zero_grad()
        loss = torch.nn.functional.mse_loss(model(x), y)
        loss.backward()
        optimizer.step()
        print(f"epoch={epoch} mse={loss.item():.5g}", flush=True)
        torch.save({"model": model.state_dict(), "epoch": epoch}, dest / "checkpoint.pt")
        commit()
    np.savez(dest / "model.npz", weight=model.weight.detach().cpu().numpy(),
             bias=model.bias.detach().cpu().numpy())
    return dict(device=torch.cuda.get_device_name(0), model="model.npz")
