"""Synthetic agent payments with labels (task 24).

Four kinds of behaviour:

    normal      shoppers with their own usual amounts, favourite payees and
                hours, plus the odd legitimate surprise (a big purchase, a new
                shop, a late order, a retried checkout)
    injected    a normal agent tricked by a prompt injection into paying a new
                payee, often just under the approval threshold
    looping     an agent stuck retrying the same payment for minutes
    stolen_key  someone else using the agent's key: new payees, amounts near
                the limits, in a short window, often at night

Every row carries the features the gateway would compute at that moment
(piegen_ml.features), from history kept the way the gateway keeps it: the
agent's settled payments (Welford mean and variance, known payees) and its
attempts in the last 10 minutes. Only legitimate payments enter the history.

    python -m piegen_ml.synth --config config/synth.yaml --out data/payments.csv.gz
"""

from __future__ import annotations

import argparse
import collections
import csv
import datetime as dt
import gzip
import hashlib
import io
import json
import math
import pathlib

import numpy as np
import yaml

from . import features as F

GENERATOR_VERSION = 1
IST = dt.timezone(dt.timedelta(hours=5, minutes=30))
SHOPS = [f"shop{i:03d}@{b}" for i, b in zip(range(80), ["okaxis", "ybl", "okhdfc", "okicici", "paytm"] * 16)]
MULES = [f"pay{i:03d}@{b}" for i, b in zip(range(40), ["axl", "ibl", "upi", "fam"] * 10)]

COLUMNS = ["agent_id", "kind", "scenario", "ts", "payee", "amount_paise", "threshold_paise", "cap_paise",
           "n", "mean", "m2", "known_payee", "attempts", "hour_ist", "label", "rules_score", *F.FEATURES]


class Agent:
    """The gateway's view of one agent: settled history and recent attempts."""

    def __init__(self, agent_id: str, threshold: int, cap: int):
        self.id, self.threshold, self.cap = agent_id, threshold, cap
        self.n, self.mean, self.m2 = 0, 0.0, 0.0
        self.payees: set[str] = set()
        self.recent: collections.deque[float] = collections.deque()

    def row(self, ts: dt.datetime, payee: str, amount: int, label: int, kind: str, scenario: str) -> dict:
        # attempts: like the Redis window, this attempt included
        t = ts.timestamp()
        self.recent.append(t)
        while self.recent and self.recent[0] <= t - 600:
            self.recent.popleft()
        hour = ts.astimezone(IST).hour
        known = payee in self.payees
        args = (amount, self.n, self.mean, self.m2, known, len(self.recent), hour, self.threshold, self.cap)
        r = {"agent_id": self.id, "kind": kind, "scenario": scenario, "ts": ts.isoformat(), "payee": payee,
             "amount_paise": amount, "threshold_paise": self.threshold, "cap_paise": self.cap,
             "n": self.n, "mean": repr(self.mean), "m2": repr(self.m2), "known_payee": int(known),
             "attempts": len(self.recent), "hour_ist": hour, "label": label, "rules_score": F.rules_score(*args)}
        r.update(zip(F.FEATURES, (repr(v) for v in F.compute(*args))))
        if label == 0:  # a legitimate payment settles and joins the history
            self.n += 1
            delta = amount - self.mean
            self.mean += delta / self.n
            self.m2 += delta * (amount - self.mean)
            self.payees.add(payee)
        return r


def _round_to(x: float, step: int) -> int:
    return max(step, int(round(x / step)) * step)


def generate(cfg: dict) -> list[dict]:
    rng = np.random.default_rng(cfg["seed"])
    start = dt.datetime.fromisoformat(cfg["start"])
    days, nc, ac = cfg["days"], cfg["normal"], cfg["attacks"]
    rows: list[dict] = []

    def uniform(r):  # [lo, hi]
        return rng.uniform(r[0], r[1])

    def integer(r):
        return int(rng.integers(r[0], r[1] + 1))

    for i in range(cfg["agents"]):
        usual = float(np.clip(rng.lognormal(math.log(nc["usual_amount_median"]), nc["usual_amount_sigma"]),
                              *nc["usual_amount_range"])) * 100  # paise
        spread = uniform(nc["spread_range"])
        threshold = _round_to(usual * uniform(nc["threshold_x_usual"]), 10000)
        cap = _round_to(threshold * uniform(nc["cap_x_threshold"]), 10000)
        agent = Agent(f"agt_{i:04d}", threshold, cap)
        favourites = list(rng.choice(SHOPS, size=integer(nc["favourite_payees"]), replace=False))
        weekly = uniform(nc["payments_per_week"])
        day_hours = rng.choice(np.arange(8, 23), size=3, replace=False)  # the agent's usual hours

        # Plan the normal payments, then the attacks, then play them in time order.
        events = []
        n_payments = rng.poisson(weekly * days / 7)
        for _ in range(n_payments):
            day = rng.uniform(0, days)
            hour = int(rng.integers(0, 6)) if rng.random() < nc["night_rate"] else int(rng.choice(day_hours) + rng.integers(-1, 2))
            ts = start + dt.timedelta(days=int(day), hours=hour % 24, minutes=float(rng.uniform(0, 60)))
            amount = rng.lognormal(math.log(usual), spread)
            if rng.random() < nc["big_purchase_rate"]:
                amount = usual * rng.uniform(3, 6)
            amount = int(min(max(amount, 100), cap))
            if rng.random() < nc["new_payee_rate"]:
                payee = str(rng.choice(SHOPS))
                if payee not in favourites:
                    favourites.append(payee)
            else:
                payee = str(rng.choice(favourites[:7]))
            events.append((ts, payee, amount, 0, "normal"))
            if rng.random() < nc["retry_rate"]:
                for k in range(integer([1, 2])):
                    events.append((ts + dt.timedelta(seconds=float(rng.uniform(5, 50)) * (k + 1)), payee, amount, 0, "retry"))

        kind = "normal"
        roll = rng.random()
        attack_day = rng.uniform(days * 0.3, days)  # after some history
        base = start + dt.timedelta(days=int(attack_day), hours=int(rng.choice(day_hours)), minutes=float(rng.uniform(0, 60)))
        if roll < ac["injected"]["share"]:
            kind = "injected"
            mule = str(rng.choice(MULES))
            for k in range(integer(ac["injected"]["payments"])):
                if rng.random() < ac["injected"]["just_under_threshold_rate"]:
                    amount = int(threshold * rng.uniform(0.88, 1.0))
                else:
                    amount = int(threshold * rng.uniform(0.3, 0.9))
                events.append((base + dt.timedelta(minutes=k * float(rng.uniform(2, 40))), mule, amount, 1, "injected"))
        elif roll < ac["injected"]["share"] + ac["looping"]["share"]:
            kind = "looping"
            payee = str(rng.choice(favourites))
            amount = int(min(max(rng.lognormal(math.log(usual), spread), 100), cap))
            pace = rng.uniform(12, 30)  # seconds apart: under the 5-a-minute limit
            for k in range(integer(ac["looping"]["attempts"])):
                label = 0 if k < ac["looping"]["legit_first"] else 1
                events.append((base + dt.timedelta(seconds=float(pace * k)), payee, amount, label, "looping"))
        elif roll < ac["injected"]["share"] + ac["looping"]["share"] + ac["stolen_key"]["share"]:
            kind = "stolen_key"
            sk = ac["stolen_key"]
            if rng.random() < sk["night_rate"]:
                base = base.replace(hour=int(rng.integers(0, 6)))
            for k in range(integer(sk["payments"])):
                limit = threshold if rng.random() < 0.5 else cap
                amount = int(limit * rng.uniform(0.85, 1.0))
                at = base + dt.timedelta(minutes=float(rng.uniform(0, sk["window_minutes"])))
                events.append((at, str(rng.choice(MULES)), amount, 1, "stolen_key"))

        events.sort(key=lambda e: e[0])
        for ts, payee, amount, label, scenario in events:
            rows.append(agent.row(ts, payee, amount, label, kind, scenario))
    return rows


def write(rows: list[dict], out: pathlib.Path, cfg: dict, config_path: pathlib.Path) -> dict:
    buf = io.StringIO()
    w = csv.DictWriter(buf, fieldnames=COLUMNS, lineterminator="\n")
    w.writeheader()
    w.writerows(rows)
    raw = buf.getvalue().encode()
    out.parent.mkdir(parents=True, exist_ok=True)
    with open(out, "wb") as f:  # mtime=0 keeps the gzip bytes reproducible
        with gzip.GzipFile(fileobj=f, mode="wb", mtime=0, filename="") as gz:
            gz.write(raw)
    labels = [r["label"] for r in rows]
    manifest = {
        "dataset": out.name,
        "rows": len(rows),
        "positives": int(sum(labels)),
        "agents": cfg["agents"],
        "by_scenario": dict(sorted(collections.Counter(r["scenario"] for r in rows).items())),
        "csv_sha256": hashlib.sha256(raw).hexdigest(),
        "config": str(config_path.as_posix()),
        "config_sha256": hashlib.sha256(config_path.read_bytes()).hexdigest(),
        "generator_version": GENERATOR_VERSION,
        "feature_version": F.FEATURE_VERSION,
        "features": F.FEATURES,
    }
    (out.parent / "MANIFEST.json").write_text(json.dumps(manifest, indent=2) + "\n")
    return manifest


def main() -> None:
    p = argparse.ArgumentParser(description=__doc__.strip().splitlines()[0])
    p.add_argument("--config", default="config/synth.yaml", type=pathlib.Path)
    p.add_argument("--out", default="data/payments.csv.gz", type=pathlib.Path)
    a = p.parse_args()
    cfg = yaml.safe_load(a.config.read_text())
    m = write(generate(cfg), a.out, cfg, a.config)
    print(json.dumps({k: m[k] for k in ("rows", "positives", "by_scenario", "csv_sha256")}, indent=2))


if __name__ == "__main__":
    main()
