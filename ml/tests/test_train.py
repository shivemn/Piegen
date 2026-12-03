import json

import numpy as np

from piegen_ml import features as F
from piegen_ml import train as T


def test_split_keeps_agents_apart():
    df = T.load()
    tr, te = T.split(df)
    assert set(tr.agent_id).isdisjoint(te.agent_id)
    assert len(tr) + len(te) == len(df)


def test_score_rounds_like_go():
    # Go: int(math.Round(p * 100)), which rounds halves away from zero
    assert list(T.score(np.array([0.0, 0.004999, 0.005, 0.395, 0.9949, 1.0]))) == [0, 0, 1, 40, 99, 100]


def test_retraining_reproduces_the_committed_model():
    tr, _ = T.split(T.load())
    b = T.train(tr)
    retrained = json.loads(json.dumps(b.dump_model(num_iteration=b.best_iteration)))
    committed = json.loads(T.MODEL_OUT.read_text())
    assert committed["feature_names"] == F.FEATURES
    assert retrained["tree_info"] == committed["tree_info"]
