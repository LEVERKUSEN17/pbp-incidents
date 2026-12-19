import json
import sqlite3
import tempfile
import unittest
from pathlib import Path

from pbp_incidents import db, ingest, l2m, summarize, taxonomy

BASE_DIR = Path(__file__).resolve().parent.parent
EXAMPLES = BASE_DIR / "examples" / "breaking_events.json"


class TaxonomyTests(unittest.TestCase):
    def test_taxonomy_counts_and_validation(self):
        tax = taxonomy.load_taxonomy()
        self.assertEqual(len(tax.categories), 9)
        self.assertGreaterEqual(len(tax.types), 40)
        info = tax.type_info("player_conduct.player_protest")
        self.assertEqual(info.category_code, "player_conduct")
        self.assertEqual(info.subcategory_code, "protest")
        # legacy alias
        self.assertEqual(tax.resolve_type("player_protest"), "player_conduct.player_protest")
        # mismatch rejected
        with self.assertRaises(taxonomy.TaxonomyError):
            tax.validate_classification({
                "category": "officiating",
                "subcategory": "protest",
                "type": "player_conduct.player_protest",
                "pbp_recorded": False,
            })
        # PBP-recorded events rejected
        with self.assertRaises(taxonomy.TaxonomyError):
            tax.validate_classification({
                "type": "player_conduct.player_protest",
                "pbp_recorded": True,
            })


class IngestTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.db_path = Path(self.tmp.name) / "test.db"
        self.conn = db.open_db(self.db_path)

    def tearDown(self):
        self.conn.close()
        self.tmp.cleanup()

    def test_fresh_schema_seeded(self):
        cats = self.conn.execute("SELECT COUNT(*) FROM event_categories").fetchone()[0]
        types = self.conn.execute("SELECT COUNT(*) FROM incident_types").fetchone()[0]
        self.assertEqual(cats, 9)
        self.assertEqual(types, 48)
        self.assertEqual(self.conn.execute("SELECT value FROM meta WHERE key='schema_version'").fetchone()[0], "3")

    def test_ingest_absorb_and_idempotency(self):
        payload = json.loads(EXAMPLES.read_text())
        result = ingest.ingest_payload(self.conn, payload)
        self.assertEqual(result["totals"]["received"], 4)
        self.assertEqual(result["totals"]["created"], 3)
        self.assertEqual(result["totals"]["absorbed"], 1)
        self.assertEqual(result["totals"]["duplicate"], 0)
        self.assertEqual(result["totals"]["rejected"], 0)
        self.assertEqual(result["totals"]["breaking"], 2)
        actions = [r["action"] for r in result["results"]]
        self.assertEqual(actions, ["created", "absorbed", "created", "created"])

        inc = self.conn.execute(
            "SELECT * FROM unrecorded_events WHERE incident_id = 1"
        ).fetchone()
        self.assertEqual(inc["incident_type"], "crowd_environment.object_thrown")
        self.assertEqual(inc["category_code"], "crowd_environment")
        self.assertEqual(inc["subcategory_code"], "objects")
        self.assertEqual(inc["severity"], "high")
        self.assertEqual(inc["event_status"], "monitoring")
        self.assertEqual(inc["verification_status"], "corroborated")
        self.assertEqual(inc["absorption_count"], 2)
        self.assertIn("EXAMPLE UPDATE", inc["description"])

        ev_count = self.conn.execute(
            "SELECT COUNT(*) FROM incident_evidence WHERE incident_id = 1"
        ).fetchone()[0]
        self.assertEqual(ev_count, 2)

        # Re-ingesting the same payload is idempotent: all duplicates, no new rows.
        result2 = ingest.ingest_payload(self.conn, payload)
        self.assertEqual(result2["totals"]["duplicate"], 4)
        self.assertEqual(result2["totals"]["created"], 0)
        self.assertEqual(
            self.conn.execute("SELECT COUNT(*) FROM unrecorded_events").fetchone()[0], 3
        )
        self.assertEqual(
            self.conn.execute("SELECT COUNT(*) FROM incident_evidence").fetchone()[0], 4
        )
        inc2 = self.conn.execute(
            "SELECT absorption_count, event_status, description FROM unrecorded_events WHERE incident_id=1"
        ).fetchone()
        self.assertEqual(inc2["absorption_count"], 2)
        self.assertEqual(inc2["event_status"], "monitoring")
        self.assertIn("EXAMPLE UPDATE", inc2["description"])

    def test_validation_rejected_is_logged(self):
        result = ingest.ingest_payload(self.conn, {
            "game_id": "G-BAD",
            "classification": {
                "category": "crowd_environment",
                "subcategory": "objects",
                "type": "player_conduct.player_protest",
                "pbp_recorded": False,
            },
            "description": "bad classification",
            "source": {"source_type": "manual"},
        })
        self.assertEqual(result["totals"]["rejected"], 1)
        self.assertEqual(result["results"][0]["action"], "rejected")
        self.assertIn("does not match", result["results"][0]["error"])
        logged = self.conn.execute(
            "SELECT action, error FROM incident_ingestions ORDER BY ingest_id DESC LIMIT 1"
        ).fetchone()
        self.assertEqual(logged["action"], "rejected")
        self.assertIn("does not match", logged["error"])

    def test_summary_and_persist(self):
        ingest.ingest_payload(self.conn, json.loads(EXAMPLES.read_text()))
        summary = summarize.build_summary(self.conn, game_id="EXAMPLE-20261219-BOS")
        self.assertEqual(summary["totals"]["incidents"], 3)
        self.assertEqual(summary["totals"]["breaking"], 2)
        self.assertEqual(summary["by_category"][0]["count"], 1)
        self.assertIn("## Breaking / High-Attention Incidents", summary["text"])
        summary_id = summarize.persist_summary(
            self.conn, scope="game", scope_key="EXAMPLE-20261219-BOS", summary=summary
        )
        row = self.conn.execute(
            "SELECT scope, incident_count, summary_text FROM incident_summaries WHERE summary_id=?",
            (summary_id,),
        ).fetchone()
        self.assertEqual(row["scope"], "game")
        self.assertEqual(row["incident_count"], 3)
        self.assertIn("PBP-Unrecorded Events Summary", row["summary_text"])

    def test_l2m_classification_helpers(self):
        tax = taxonomy.load_taxonomy()
        self.assertEqual(l2m.classify_l2m_call(tax, "CNC", "Foul: Personal").code, "officiating.uncalled_foul")
        self.assertEqual(l2m.classify_l2m_call(tax, "INC", "Stoppage: Out-of-Bounds").code, "officiating.uncalled_violation")
        self.assertEqual(l2m.parse_period("Q4"), 4)
        self.assertEqual(l2m.parse_period("OT2"), 6)
        self.assertEqual(
            l2m.infer_team_abbr("Hauser (BOS) beats Brunson (NYK)", "Sam Hauser", {"BOS", "NYK"}),
            "BOS",
        )


if __name__ == "__main__":
    unittest.main()
