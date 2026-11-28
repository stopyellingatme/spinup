"""Tests for summaries and merged latency histograms."""
import unittest
from . import stats


def histogram(ns, count):
    return {"unit": "ns", "sig_digits": 3, "total": count, "sum_ns": ns * count,
            "max_ns": ns, "counts": [[stats.hist_index(ns), count]]}


class StatsTest(unittest.TestCase):
    def test_summary(self):
        self.assertIsNone(stats.summary([]))
        self.assertIsNone(stats.summary([1])["cv"])
        self.assertFalse(stats.summary([99, 101])["cv_flag"])
        self.assertTrue(stats.summary([90, 110])["cv_flag"])
        self.assertEqual(stats.summary([1, 2, 3])["median"], 2)

    def test_histogram_boundaries(self):
        for ns in [0, 2047, 2048, 4095, 4096, 1000000]:
            low, high = stats.hist_bounds(stats.hist_index(ns))
            self.assertLessEqual(low, ns)
            self.assertGreaterEqual(high, ns)
        self.assertEqual(stats.hist_index(1000000), 11169)
        self.assertEqual(stats.hist_bounds(11169), (999936, 1000447))

    def test_merge_and_rank(self):
        a, b = histogram(1000000, 5994), histogram(5000000, 6)
        h = stats.merge([a, b])
        self.assertEqual(h["total"], 6000)
        self.assertEqual(h["sum_ns"], 6024000000)
        self.assertEqual(h["max_ns"], 5000000)
        self.assertLess(stats.quantile_ns(h, .999), 1100000)
        self.assertLessEqual(stats.quantile_ns(h, 1), h["max_ns"])
        self.assertIsNone(stats.percentiles_ms(h)["p999"])
        self.assertIsNotNone(stats.percentiles_ms(histogram(1, 10000))["p999"])
        self.assertEqual(stats.merge([a, a])["counts"][0][1], 11988)
        for change in [{"unit": "ms"}, {"sig_digits": 2}]:
            with self.assertRaises(ValueError):
                stats.merge([a, dict(b, **change)])
        self.assertEqual(stats.quantile_ns(stats.merge([]), .99), 0)

    def test_merged_percentile_is_not_median(self):
        hists = [histogram(1000000, 100), histogram(50000000, 10000), histogram(2000000, 100)]
        self.assertGreater(stats.percentiles_ms(stats.merge(hists))["p99"], 49)
        self.assertLess(stats.summary([stats.percentiles_ms(h)["p99"] for h in hists])["median"], 3)

    def test_placement(self):
        self.assertTrue(stats.placement_spread({"A": [1, 2], "B": [5, 6]})["flag"])
        self.assertFalse(stats.placement_spread({"A": [1, 5], "B": [2, 6]})["flag"])
        self.assertIsNone(stats.placement_spread({"A": [1], "B": []})["spread"])
