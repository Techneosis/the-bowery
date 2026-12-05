"""`office doctor` and `office bus topics`, in dev mode.

doctor says what this node's seat can read and publish, as whom, and each gap
with the exact line of the region file that closes it. bus topics lists every
topic the seat can see, with its rate and since when it's been silent, and a
catalogue generated from a directory of JSON Schemas (one
<topic>.schema.json each), read by path.

    python3 -m unittest discover tests
"""

import datetime
import json
import os
import unittest

import _keys
from test_offices_bus import BusNode

ORDER = {
    "$schema": "https://json-schema.org/draft/2020-12/schema",
    "title": "shop.order",
    "description": "An order was placed.",
    "type": "object",
    "required": ["id", "state"],
    "properties": {
        "id": {"type": "string", "description": "the order's id"},
        "state": {"type": "string", "enum": ["placed", "paid"], "description": "where it is"},
        "total": {"type": "integer", "minimum": 0, "description": "in cents"},
        "at": {"type": "string", "format": "date-time", "description": "when"},
    },
}

DONE = {
    "title": "job.done",
    "description": "A job ended.",
    "type": "object",
    "required": ["job"],
    "properties": {"job": {"type": "string", "description": "the job's id"}},
    "examples": [{"job": "j-42"}],
}


def iso(t):
    return t.astimezone(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


class WithSchemas(BusNode):
    """A bus node and a schemas directory: the helpers, no tests of its own."""

    def setUp(self):
        super().setUp()
        self.schemas = self.t / "schemas"
        self.schemas.mkdir()
        (self.schemas / "shop.order.schema.json").write_text(json.dumps(ORDER))
        (self.schemas / "job.done.schema.json").write_text(json.dumps(DONE))
        (self.schemas / "README.md").write_text("not a schema")

    def doctor(self, *args, seat="bob"):
        return self.office("doctor", *args, env={"OFFICE_BUS_AS": seat} if seat else {})

    def office_as(self, *args, env):
        r = self.office(*args, env=env)
        self.assertEqual(r.returncode, 0, r.stderr)
        return r.stdout


@unittest.skipUnless(_keys.have_ssh_keygen(), "needs ssh-keygen")
class Doctor(WithSchemas):

    def test_names_a_missing_grant_and_its_fix_line(self):
        self.serve()
        r = self.doctor("--read", "job.done,job.started", "--publish", "job.started")
        self.assertEqual(r.returncode, 2, r.stderr)
        out = r.stdout
        self.assertIn("region    region-a", out)
        self.assertIn("seat      bob", out)
        self.assertIn("reads     job.done", out)
        self.assertIn("publishes -", out)
        self.assertIn("bob can't read job.started", out)
        self.assertNotIn("can't read job.done", out)
        region = str(self.etc / "region.toml")
        self.assertIn(f'{region}, [bus.seats.bob]: read = ["job.done", "job.started"]', out)
        self.assertIn("bob can't publish job.started", out)
        self.assertIn(f'{region}, [bus.seats.bob]: publish = ["job.started"]', out)
        self.assertIn("restart the bus node", out)

        # alice has it all: no gaps, exit 0.
        r = self.doctor("--read", "job.done,job.started", "--publish", "job.*", seat="alice")
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("no gaps", r.stdout)

    def test_a_seat_with_no_grants_gets_its_table(self):
        self.serve()
        r = self.doctor("--read", "job.*", seat="carol")
        self.assertEqual(r.returncode, 2, r.stderr)
        self.assertIn("carol has no [bus.seats.carol]", r.stdout)
        self.assertIn('[bus.seats.carol]\n', r.stdout)
        self.assertIn('read = ["job.*"]', r.stdout)

    def test_the_catalogue_is_what_a_seat_should_read(self):
        self.serve()
        r = self.doctor("--schemas", str(self.schemas))
        self.assertEqual(r.returncode, 2, r.stderr)
        self.assertIn("bob can't read shop.order", r.stdout)
        self.assertIn('read = ["job.done", "shop.order"]', r.stdout)
        r = self.doctor("--schemas", str(self.schemas), seat="alice")
        self.assertEqual(r.returncode, 0, r.stdout)

    def test_no_node_is_a_gap_with_its_fix(self):
        r = self.doctor()
        self.assertEqual(r.returncode, 2, r.stderr)
        self.assertIn("no bus node", r.stdout)
        self.assertIn("office bus serve", r.stdout)
        # The grants still come from the region file.
        self.assertIn("reads     job.done", r.stdout)

    def test_json(self):
        self.serve()
        r = self.doctor("--read", "job.started", "--json")
        self.assertEqual(r.returncode, 2, r.stderr)
        d = json.loads(r.stdout)
        self.assertEqual((d["region"], d["seat"]), ("region-a", "bob"))
        self.assertEqual(d["read"], ["job.done"])
        self.assertTrue(d["node"]["up"])
        self.assertEqual([(g["what"], g["topic"]) for g in d["gaps"]], [("read", "job.started")])
        self.assertEqual(d["gaps"][0]["fix"], ['read = ["job.done", "job.started"]'])


@unittest.skipUnless(_keys.have_ssh_keygen(), "needs ssh-keygen")
class Topics(WithSchemas):
    def test_lists_a_silent_topic_with_its_since_time(self):
        self.serve()
        self.bus_ok("publish", "job.started")
        self.bus_ok("publish", "job.done")
        self.bus_ok("publish", "job.done")
        last = json.loads(self.bus_ok("publish", "job.done", "--json"))["event"]["at"]

        out = self.bus_ok("topics")
        rows = {l.split()[0]: l for l in out.splitlines()[1:] if l.strip()}
        self.assertIn("live", rows["job.done"])
        self.assertIn("3/h", rows["job.done"])
        self.assertIn("1/h", rows["job.started"])

        later = iso(datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(hours=3))
        out = self.office_as("bus", "topics", env={"OFFICE_BUS_AS": "alice", "OFFICE_NOW": later})
        rows = {l.split()[0]: l for l in out.splitlines()[1:] if l.strip()}
        self.assertIn(f"silent since {last}", rows["job.done"])
        self.assertIn("0/h", rows["job.done"])

        # bob sees job.done alone.
        out = self.bus_ok("topics", seat="bob")
        self.assertIn("job.done", out)
        self.assertNotIn("job.started", out)

    def test_catalogue_topics_never_seen_and_unreadable(self):
        self.serve()
        self.bus_ok("publish", "job.done")
        out = self.bus_ok("topics", "--schemas", str(self.schemas))
        rows = {l.split()[0]: l for l in out.splitlines()[1:] if l.strip()}
        self.assertIn("never seen", rows["shop.order"])
        out = self.bus_ok("topics", "--schemas", str(self.schemas), seat="bob")
        rows = {l.split()[0]: l for l in out.splitlines()[1:] if l.strip()}
        self.assertIn("not yours to read", rows["shop.order"])

    def test_catalogue(self):
        # The catalogue needs no node: it's the schemas.
        out = self.bus_ok("topics", "--schemas", str(self.schemas), "--catalogue")
        self.assertIn("shop.order  An order was placed.", out)
        lines = [" ".join(l.split()) for l in out.splitlines()]
        self.assertIn("id string required the order's id", lines)
        self.assertIn("state string required where it is (placed, paid)", lines)
        self.assertIn("at string (date-time) when", lines)
        self.assertIn("total integer in cents", lines)
        ex = json.loads(out.split("shop.order")[1].split("example ")[1].splitlines()[0])
        self.assertEqual(ex["state"], "placed")
        self.assertIsInstance(ex["total"], int)
        # A schema's own example wins.
        self.assertIn('example {"job":"j-42"}', out)
        out = self.bus_ok("topics", "--schemas", str(self.schemas), "--catalogue", "--json")
        cat = json.loads(out)
        self.assertEqual([t["topic"] for t in cat], ["job.done", "shop.order"])
        self.assertEqual(cat[1]["fields"][0], {"name": "id", "type": "string", "required": True,
                                               "description": "the order's id"})

    def test_schemas_from_the_environment(self):
        out = self.office_as("bus", "topics", "--catalogue",
                             env={"OFFICE_BUS_AS": "alice", "OFFICE_BUS_SCHEMAS": str(self.schemas)})
        self.assertIn("shop.order", out)

    def test_a_bad_schema_is_an_error_naming_it(self):
        (self.schemas / "shop.broken.schema.json").write_text("{")
        r = self.bus("topics", "--schemas", str(self.schemas), "--catalogue")
        self.assertEqual(r.returncode, 1)
        self.assertIn("shop.broken.schema.json", r.stderr)

