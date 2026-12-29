import json
import threading
import unittest
from contextlib import nullcontext
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch
from uuid import uuid4

from package_training import package
from training_runtime import digest, execute, latest_checkpoint, previous_run, seal_checkpoint, telemetry


class TrainingTest(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory(dir=".")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.source = self.root / "pairs.csv"
        self.source.write_text("1,2")
        self.sha = digest(self.source)
        self.request = dict(run=str(uuid4()), sha256=self.sha, epochs=1,
                            fileName="pairs.csv", packageSHA256="b" * 64)

    def test_optional_telemetry(self):
        emitted = threading.Event()
        with patch("training_runtime.subprocess.check_output", return_value="75, 128\n"), \
                patch("builtins.print", side_effect=lambda *a, **kw: emitted.set()) as output:
            with telemetry():
                self.assertTrue(emitted.wait(2))
            output.assert_called_once_with(
                'GPU_BRIDGE_METRICS {"utilization":75,"memoryMiB":128}', flush=True
            )
        with patch("training_runtime.subprocess.check_output", side_effect=FileNotFoundError):
            with telemetry():
                pass

    def test_package_is_reproducible_and_does_not_import_source(self):
        src = self.root / "src"
        src.mkdir()
        init = src / "__init__.py"
        init.write_text("raise RuntimeError()\ndef fit(): pass")

        def build(name):
            out = self.root / name
            package(src, out, "demo-v1", "data", "models", self.sha, ["rate"])
            compile((out / "app.py").read_text(), "app.py", "exec")
            target = json.loads((out / "workload.json").read_text())["spec"]["modal"]
            return target["training"]["packageSHA256"]

        first = build("one")
        self.assertEqual(first, build("two"))
        init.write_text("def fit(): pass")
        self.assertNotEqual(first, build("three"))
        (src / "other.py").symlink_to("../../../outside")
        with self.assertRaises(ValueError):
            build("bad")

    @patch("training_runtime.telemetry", nullcontext)
    def invoke(self, fit):
        return json.loads(execute(json.dumps(self.request), "b" * 64, self.sha, ["rate"],
                                  fit, lambda: None, self.root, self.root))

    def test_checkpoint_and_manifest(self):
        def fit(source, dest, epochs, parameters, previous, commit):
            if previous:
                self.assertEqual((previous / "checkpoint.pt").read_text(), "1")
            (dest / "checkpoint.pt").write_text(str(epochs))
            (dest / "model.bin").write_text("weights")
            return dict(device="Tesla T4", model="model.bin")

        result = self.invoke(fit)
        run = self.root / self.request["run"]
        self.assertEqual(result["manifestSHA256"], digest(run / "manifest.json"))
        self.assertEqual(result["sha256"], digest(run / "model.bin"))
        self.request.update(resumeRun=run.name, run=str(uuid4()), epochs=2)
        self.invoke(fit)
        (run / "checkpoint.pt").write_text("corrupt")
        self.request["run"] = str(uuid4())
        with self.assertRaisesRegex(ValueError, "corrupt"):
            self.invoke(fit)

    def test_reject_bad_inputs_before_training(self):
        for key, value in [("run", "../run"), ("fileName", "../pairs.csv"),
                           ("parameters", {"exec": "ignored"}), ("packageSHA256", "f" * 64)]:
            with self.subTest(key=key), patch.dict(self.request, {key: value}):
                with self.assertRaises(ValueError):
                    self.invoke(self.fail)
        self.source.write_text("different")
        with self.assertRaisesRegex(ValueError, "SHA-256"):
            self.invoke(self.fail)

    def test_failed_checkpoint_not_published(self):
        def fail(source, dest, epochs, parameters, previous, commit):
            (dest / "checkpoint.pt").touch()
            commit()
            raise RuntimeError("interrupted")

        with self.assertRaises(RuntimeError):
            self.invoke(fail)
        self.request.update(resumeRun=self.request["run"], run=str(uuid4()))
        with self.assertRaisesRegex(ValueError, "completed"):
            self.invoke(self.fail)

    def test_mnist_recovers_only_sealed_epochs(self):
        run = self.root / self.request["run"]
        run.mkdir()
        first = run / "epoch-1.pt"
        first.write_bytes(b"complete")
        seal_checkpoint(first, self.sha)
        (run / "epoch-2.pt").write_bytes(b"interrupted")
        prior = previous_run(self.root, run.name, self.sha, "")
        self.assertEqual(latest_checkpoint(prior, self.sha), first)
        first.write_bytes(b"bad")
        with self.assertRaisesRegex(ValueError, "Corrupt"):
            previous_run(self.root, run.name, self.sha, "")
