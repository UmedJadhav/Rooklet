import importlib.util
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location("burn", Path(__file__).with_name("poc-burn.py"))
burn = importlib.util.module_from_spec(spec)
spec.loader.exec_module(burn)

class BurnTests(unittest.TestCase):
    def test_missing_and_sparse_are_not_success(self):
        for rows in [[], [{"time": 21600, "good": False}]]:
            result = burn.evaluate(rows, 21600)
            self.assertEqual(result["coverage"], "insufficient")
            self.assertEqual(result["alerts"], [])

    def test_paired_windows_and_recovery(self):
        rows = [{"time": t, "good": t <= 21000} for t in range(60, 21601, 60)]
        self.assertEqual(burn.evaluate(rows, 21600)["alerts"], ["fast", "slow"])
        for row in rows:
            if row["time"] > 21300:
                row["good"] = True
        self.assertEqual(burn.evaluate(rows, 21600)["alerts"], ["slow"])

    def test_future_and_stale_samples_do_not_fill_gaps(self):
        rows = [{"time": t, "good": True} for t in range(60, 21601, 60)]
        self.assertEqual(burn.evaluate(rows, 21600)["coverage"], "complete")
        rows = rows[:-2] + [{"time": 22000, "good": True}]
        self.assertEqual(burn.evaluate(rows, 21600)["coverage"], "insufficient")

if __name__ == "__main__":
    unittest.main()
