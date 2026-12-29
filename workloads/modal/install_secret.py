"""Install the short-lived trial profile only on the local GPUBridge kind cluster."""

import json
import subprocess

from modal.config import config


def main():
    credentials = {
        "MODAL_" + key.upper(): config.get(key, profile="gpu-bridge", use_env=False)
        for key in ("token_id", "token_secret")
    }
    if not all(credentials.values()):
        raise SystemExit("Authenticate the gpu-bridge profile first.")
    secret = {
        "apiVersion": "v1",
        "kind": "Secret",
        "metadata": {"name": "modal-credentials", "namespace": "gpu-bridge-system"},
        "stringData": credentials,
    }
    subprocess.run(
        ["kubectl", "--context", "kind-gpu-bridge", "create", "-f", "-"],
        input=json.dumps(secret),
        text=True,
        check=True,
    )


if __name__ == "__main__":
    main()
