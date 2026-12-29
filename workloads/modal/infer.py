"""Run the exported model on the Mac CPU without PyTorch or a Modal login."""

import argparse
import hashlib
import json
from pathlib import Path

import numpy as np


def predict(weights, images):
    x = images.reshape(-1, 784).astype(np.float32) / 255
    hidden = np.maximum(x @ weights["0.weight"].T + weights["0.bias"], 0)
    return (hidden @ weights["2.weight"].T + weights["2.bias"]).argmax(1)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("dataset", type=Path)
    parser.add_argument("artifacts", type=Path)
    parser.add_argument("--index", type=int, default=0)
    args = parser.parse_args()
    model = args.artifacts / "model.npz"
    metrics = json.loads((args.artifacts / "metrics.json").read_text())
    if hashlib.sha256(model.read_bytes()).hexdigest() != metrics["sha256"]:
        raise ValueError("Downloaded model checksum mismatch")
    with np.load(model, allow_pickle=False) as weights, np.load(args.dataset, allow_pickle=False) as data:
        images, labels = data["x_test"], data["y_test"]
        predictions = predict(weights, images)
    i = args.index
    if not 0 <= i < len(labels):
        parser.error("index outside the test set")
    for row in images[i]:
        print("".join(" .:+#"[int(pixel) * 4 // 255] for pixel in row))
    print(f"Image {i}: predicted {predictions[i]}, actual {labels[i]}")
    accuracy = float(np.mean(predictions == labels))
    print(f"Local CPU: {accuracy:.2%} on {len(labels)} test digits")
    if len(labels) != metrics["samples"] or abs(accuracy - metrics["correct"]/len(labels)) > 0.001:
        raise ValueError("Local inference disagrees with the saved test metrics")


if __name__ == "__main__":
    main()
