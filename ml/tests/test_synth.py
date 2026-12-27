import csv
import gzip
import hashlib
import io
import json
import math
import pathlib

import yaml

from piegen_ml import features as F
from piegen_ml import synth

ML = pathlib.Path(__file__).resolve().parents[1]


def small_config():
    cfg = yaml.safe_load((ML / "config" / "synth.yaml").read_text())
    cfg["agents"], cfg["days"] = 60, 30
    return cfg


def test_same_config_same_bytes(tmp_path):
    cfg = small_config()
    cfg_path = tmp_path / "c.yaml"
    cfg_path.write_text(yaml.safe_dump(cfg))
    a = synth.write(synth.generate(cfg), tmp_path / "a" / "p.csv.gz", cfg, cfg_path)
    b = synth.write(synth.generate(cfg), tmp_path / "b" / "p.csv.gz", cfg, cfg_path)
    assert a["csv_sha256"] == b["csv_sha256"]
    assert (tmp_path / "a" / "p.csv.gz").read_bytes() == (tmp_path / "b" / "p.csv.gz").read_bytes()


def test_committed_dataset_matches_its_manifest_and_config():
    manifest = json.loads((ML / "data" / "MANIFEST.json").read_text())
    raw = gzip.decompress((ML / "data" / manifest["dataset"]).read_bytes())
    assert hashlib.sha256(raw).hexdigest() == manifest["csv_sha256"]
    assert hashlib.sha256((ML / manifest["config"]).read_bytes()).hexdigest() == manifest["config_sha256"]
    assert manifest["features"] == F.FEATURES and manifest["feature_version"] == F.FEATURE_VERSION


def test_regenerating_reproduces_the_committed_dataset():
    manifest = json.loads((ML / "data" / "MANIFEST.json").read_text())
    cfg = yaml.safe_load((ML / manifest["config"]).read_text())
    buf = io.StringIO()
    w = csv.DictWriter(buf, fieldnames=synth.COLUMNS, lineterminator="\n")
    w.writeheader()
    w.writerows(synth.generate(cfg))
    raw = gzip.decompress((ML / "data" / manifest["dataset"]).read_bytes())
    assert hashlib.sha256(raw).hexdigest() == manifest["csv_sha256"]
    if buf.getvalue().encode() == raw:
        return

    # Platform math libraries may round log1p to adjacent binary64 values.
    # Check every cell, preserving exact serialized values everywhere else.
    expected = csv.DictReader(io.StringIO(raw.decode()))
    actual = csv.DictReader(io.StringIO(buf.getvalue()))
    assert expected.fieldnames == actual.fieldnames == synth.COLUMNS
    for i, (want, got) in enumerate(zip(expected, actual, strict=True), 1):
        for key in ("log_amount", "history_log"):
            ref = float(want.pop(key))
            text = got.pop(key)
            value = float(text)
            assert math.isfinite(value) and text == repr(value), (i, key)
            assert value in (ref, math.nextafter(ref, -math.inf), math.nextafter(ref, math.inf)), (i, key)
        assert want == got, i


def test_rows_are_labelled_and_feature_columns_recompute():
    rows = synth.generate(small_config())
    assert {r["scenario"] for r in rows} >= {"normal", "injected", "looping", "stolen_key"}
    for r in rows:
        assert r["label"] == (0 if r["scenario"] in ("normal", "retry") else r["label"])
        if r["scenario"] in ("injected", "stolen_key"):
            assert r["label"] == 1
        args = (r["amount_paise"], r["n"], float(r["mean"]), float(r["m2"]), bool(r["known_payee"]),
                r["attempts"], r["hour_ist"], r["threshold_paise"], r["cap_paise"])
        assert [repr(v) for v in F.compute(*args)] == [r[f] for f in F.FEATURES]
        assert r["rules_score"] == F.rules_score(*args)
        assert r["amount_paise"] <= r["cap_paise"]  # the policy refuses anything larger before scoring


def test_attacks_stay_out_of_the_history():
    a = synth.Agent("agt_x", 50000, 100000)
    import datetime as dt
    t = dt.datetime(2026, 9, 1, 12, tzinfo=synth.IST)
    a.row(t, "shop@ybl", 30000, 0, "normal", "normal")
    a.row(t + dt.timedelta(minutes=1), "mule@axl", 49000, 1, "injected", "injected")
    r = a.row(t + dt.timedelta(minutes=2), "mule@axl", 49000, 1, "injected", "injected")
    assert a.n == 1 and a.payees == {"shop@ybl"} and r["known_payee"] == 0
    assert r["attempts"] == 3  # but every attempt counts toward the burst window


def test_attempt_window_is_ten_minutes():
    import datetime as dt
    a = synth.Agent("agt_x", 50000, 100000)
    t = dt.datetime(2026, 9, 1, 12, tzinfo=synth.IST)
    a.row(t, "s@ybl", 100, 0, "normal", "normal")
    assert a.row(t + dt.timedelta(minutes=9, seconds=59), "s@ybl", 100, 0, "normal", "normal")["attempts"] == 2
    assert a.row(t + dt.timedelta(minutes=10), "s@ybl", 100, 0, "normal", "normal")["attempts"] == 2  # the first has left


def test_welford_matches_direct_statistics():
    import datetime as dt
    a = synth.Agent("agt_x", 10**7, 10**7)
    xs = [12000, 30000, 25000, 41000, 18000]
    for i, x in enumerate(xs):
        a.row(dt.datetime(2026, 9, 1, 12, i, tzinfo=synth.IST), "s@ybl", x, 0, "normal", "normal")
    mean = sum(xs) / len(xs)
    var = sum((x - mean) ** 2 for x in xs) / (len(xs) - 1)
    assert math.isclose(a.mean, mean) and math.isclose(a.m2 / (a.n - 1), var)
