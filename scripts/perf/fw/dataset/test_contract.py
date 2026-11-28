import json
import unittest

from fw.dataset import contract
from fw.dataset.errors import Failure
from fw.dataset.stubs import make_notes


def body(rows, **extra):
    return json.dumps({"items": rows, **extra}).encode()


class ContractTest(unittest.TestCase):
    def setUp(self):
        self.rows = make_notes(1)[11][:50]

    def fails(self, data, want, expected=None):
        with self.assertRaises(Failure) as cm:
            contract.check_w2(data, "user 1", expected)
        text = str(cm.exception)
        self.assertIn(want, text)
        self.assertIn("\nTry: ", text)

    def test_good_with_extra_top_level_key(self):
        contract.check_w2(body(self.rows, total=100), "user 1", self.rows)

    def test_missing_field(self):
        del self.rows[2]["body"]
        self.fails(body(self.rows), "item 2 misses the field body")

    def test_51st_row(self):
        self.fails(body(make_notes(1)[11][:51]), "51 items")

    def test_extra_field(self):
        self.rows[0]["user_id"] = 11
        self.fails(body(self.rows), "extra field user_id")

    def test_wrong_user(self):
        other = make_notes(2)[12][:50]
        self.fails(body(other), "not the notes of this user", self.rows)

    def test_not_object_and_not_json(self):
        self.fails(b"[]", 'key "items"')
        self.fails(b"<html>", "not JSON")

    def test_wrong_types(self):
        self.rows[0]["id"] = "1"
        self.fails(body(self.rows), "id that is not an integer")

    def test_bad_timestamp(self):
        self.rows[0]["created_at"] = "2026-01-01 00:00:00"
        self.fails(body(self.rows), "not an RFC 3339 timestamp")

    def test_order(self):
        self.rows[1], self.rows[2] = self.rows[2], self.rows[1]
        self.fails(body(self.rows), "after the id")

    def test_instants_in_other_offsets_are_equal(self):
        self.rows[0]["created_at"] = "2026-01-01T02:01:00+02:00"
        self.rows[0]["updated_at"] = "2026-01-01T00:01:00Z"
        exp = make_notes(1)[11][:50]
        exp[0]["created_at"] = "2026-01-01T00:01:00.000000Z"
        exp[0]["updated_at"] = "2026-01-01T00:01:00.000000Z"
        contract.check_w2(body(self.rows), "user 1", exp)

    def test_different_instant(self):
        self.rows[0]["created_at"] = "2026-01-01T00:01:01Z"
        exp = make_notes(1)[11][:50]
        self.fails(body(self.rows), "created_at", exp)

    def test_contract_json_matches_checker(self):
        from pathlib import Path
        doc = json.loads((Path(contract.__file__).parent / "contract.json").read_text())
        item = doc["properties"]["items"]["items"]
        self.assertEqual(tuple(item["required"]), contract.FIELDS)
        self.assertEqual(set(item["properties"]), set(contract.FIELDS))
        self.assertFalse(item["additionalProperties"])
        self.assertEqual(doc["properties"]["items"]["minItems"], contract.ITEM_COUNT)


if __name__ == "__main__":
    unittest.main()
