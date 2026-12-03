"""Train, evaluate and export the risk model (task 25). train.ipynb walks
through these steps with plots; this module holds the code so it can be
tested and rerun.

Split by agent, never by row: an agent's payments are related, and a model
that has seen some of an agent's attacks would look better than it is.
"""

from __future__ import annotations

import json
import pathlib

import lightgbm as lgb
import numpy as np
import pandas as pd
from sklearn.metrics import average_precision_score, precision_recall_curve
from sklearn.model_selection import GroupShuffleSplit

from . import features as F

ML = pathlib.Path(__file__).resolve().parents[1]
REPO = ML.parent
MODEL_OUT = REPO / "gateway" / "internal" / "risk" / "model" / "piegen-risk.json"
PARITY_OUT = REPO / "gateway" / "internal" / "risk" / "testdata" / "parity.csv"

SEED = 20261203
PARAMS = {
    "objective": "binary",
    "learning_rate": 0.05,
    "num_leaves": 15,
    "min_data_in_leaf": 20,
    "lambda_l2": 1.0,
    "feature_fraction": 1.0,
    "bagging_fraction": 1.0,
    "num_threads": 1,          # with deterministic, the same data gives the same model
    "deterministic": True,
    "seed": SEED,
    "verbose": -1,
}
# The gateway asks a human at score >= 40 and denies above 75, i.e. >= 76.
THRESHOLDS = [20, 30, 40, 50, 60, 76, 90]


def load(path: pathlib.Path = ML / "data" / "payments.csv.gz") -> pd.DataFrame:
    return pd.read_csv(path)


def split(df: pd.DataFrame, test_size: float = 0.3, seed: int = SEED):
    """Train / test by agent."""
    gss = GroupShuffleSplit(n_splits=1, test_size=test_size, random_state=seed)
    tr, te = next(gss.split(df, groups=df["agent_id"]))
    return df.iloc[tr].reset_index(drop=True), df.iloc[te].reset_index(drop=True)


def train(df: pd.DataFrame, rounds: int = 1000) -> lgb.Booster:
    """Fit with early stopping on a further agent-level validation split."""
    fit, valid = split(df, test_size=0.2, seed=SEED + 1)
    dtrain = lgb.Dataset(fit[F.FEATURES], fit["label"], feature_name=F.FEATURES, free_raw_data=False)
    dvalid = lgb.Dataset(valid[F.FEATURES], valid["label"], reference=dtrain)
    return lgb.train(PARAMS, dtrain, num_boost_round=rounds, valid_sets=[dvalid],
                     callbacks=[lgb.early_stopping(50, verbose=False)])


def predict(booster: lgb.Booster, df: pd.DataFrame) -> np.ndarray:
    return booster.predict(df[F.FEATURES], num_iteration=booster.best_iteration)


def score(p: np.ndarray) -> np.ndarray:
    """Probability to the gateway's 0-100 risk score (Go: int(math.Round(p*100)))."""
    return np.floor(p * 100 + 0.5).astype(int)


def at_thresholds(y: np.ndarray, s: np.ndarray, thresholds=THRESHOLDS) -> pd.DataFrame:
    """Precision, recall and how many honest payments get flagged, per threshold."""
    rows = []
    for t in thresholds:
        flagged = s >= t
        tp = int((flagged & (y == 1)).sum())
        fp = int((flagged & (y == 0)).sum())
        rows.append({
            "threshold": t,
            "precision": tp / (tp + fp) if tp + fp else 1.0,
            "recall": tp / int((y == 1).sum()),
            "honest_flagged_per_1000": 1000 * fp / int((y == 0).sum()),
        })
    return pd.DataFrame(rows)


def by_scenario(df: pd.DataFrame, s: np.ndarray, threshold: int) -> pd.Series:
    """Share of each attack's payments at or above a threshold."""
    flagged = pd.Series(s >= threshold, index=df.index)
    return flagged[df["label"] == 1].groupby(df.loc[df["label"] == 1, "scenario"]).mean()


def evaluate(booster: lgb.Booster, test: pd.DataFrame) -> dict:
    y = test["label"].to_numpy()
    p = predict(booster, test)
    model_s, rules_s = score(p), test["rules_score"].to_numpy()
    both = np.maximum(model_s, rules_s)
    return {
        "test_rows": int(len(test)), "test_positives": int(y.sum()), "test_agents": int(test["agent_id"].nunique()),
        "average_precision": {"model": float(average_precision_score(y, p)),
                              "rules": float(average_precision_score(y, rules_s)),
                              "max_of_both": float(average_precision_score(y, both))},
        "thresholds": {
            "model": at_thresholds(y, model_s).to_dict("records"),
            "rules": at_thresholds(y, rules_s).to_dict("records"),
            "max_of_both": at_thresholds(y, both).to_dict("records"),
        },
        "recall_by_scenario_at_40": {"model": by_scenario(test, model_s, 40).to_dict(),
                                     "rules": by_scenario(test, rules_s, 40).to_dict(),
                                     "max_of_both": by_scenario(test, both, 40).to_dict()},
        "best_iteration": int(booster.best_iteration),
    }


def pr_curve(booster: lgb.Booster, test: pd.DataFrame):
    y = test["label"].to_numpy()
    return {"model": precision_recall_curve(y, predict(booster, test)),
            "rules": precision_recall_curve(y, test["rules_score"].to_numpy())}


def export(booster: lgb.Booster, test: pd.DataFrame, n: int = 1000) -> dict:
    """Write the model for the gateway and 1,000 parity samples for its Go test."""
    dump = booster.dump_model(num_iteration=booster.best_iteration)
    assert dump["feature_names"] == F.FEATURES, "feature order changed: update gateway/internal/risk/model.go"
    MODEL_OUT.parent.mkdir(parents=True, exist_ok=True)
    MODEL_OUT.write_text(json.dumps(dump, separators=(",", ":")) + "\n")

    # Every attack in the sample, the rest honest payments, so both sides of the trees are exercised.
    rng = np.random.default_rng(SEED)
    pos = test.index[test["label"] == 1].to_numpy()
    neg = test.index[test["label"] == 0].to_numpy()
    k = min(len(pos), n // 3)
    pick = np.concatenate([rng.choice(pos, k, replace=False), rng.choice(neg, n - k, replace=False)])
    sample = test.loc[np.sort(pick)].copy()
    sample["p"] = [repr(float(v)) for v in predict(booster, sample)]
    cols = ["amount_paise", "n", "mean", "m2", "known_payee", "attempts", "hour_ist", "threshold_paise",
            "cap_paise", "rules_score", *F.FEATURES, "p"]
    PARITY_OUT.parent.mkdir(parents=True, exist_ok=True)
    sample[cols].to_csv(PARITY_OUT, index=False, float_format="%.17g", lineterminator="\n")
    return {"model": str(MODEL_OUT.relative_to(REPO).as_posix()), "trees": len(dump["tree_info"]),
            "parity_rows": len(sample), "bytes": MODEL_OUT.stat().st_size}
