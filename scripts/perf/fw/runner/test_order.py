"""Tests for the reproducible session order."""
import unittest
from . import order, rules


class OrderTest(unittest.TestCase):
    def test_seed(self):
        self.assertEqual(order.seed_hex("105622FFabcdef"), "105622ff")
        for value in ["", "123", "xyz12345"]:
            with self.assertRaises(ValueError):
                order.seed_hex(value)

    def test_plan(self):
        p = rules.params(False)
        a = order.build_plan(["spinup", "control"], [1, 2], p, "105622ff")
        b = order.build_plan(["control", "spinup"], [2, 1], p, "105622ff")
        self.assertEqual(a, b)
        self.assertEqual(order.plan_digest(a), order.plan_digest(b))
        self.assertEqual([x["name"] for x in a["phases"]], ["rate", "measured", "sustainable", "starts"])
        rounds = a["phases"][0]["rounds"]
        for turn in rounds:
            self.assertEqual(sorted(turn), [["control", 1], ["control", 2], ["spinup", 1], ["spinup", 2]])
        self.assertNotEqual(rounds[0], rounds[1])
        self.assertEqual(rounds[0], [["control", 2], ["spinup", 2], ["control", 1], ["spinup", 1]])
