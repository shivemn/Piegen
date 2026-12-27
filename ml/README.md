# ml

The risk model: synthetic agent payments (task 24), LightGBM training and evaluation (task 25), and the export the gateway scores in pure Go (task 26).

```sh
cd ml
pip install -r requirements.txt
python -m pytest tests                                   # generator, features, training reproduce
python -m piegen_ml.synth                                # regenerate data/ from config/synth.yaml
jupyter nbconvert --to notebook --execute --inplace train.ipynb   # or open it in Jupyter / VS Code
```

| Path | What |
| --- | --- |
| `config/synth.yaml` | the generator's settings: agents, days, rates, attack mix |
| `data/payments.csv.gz` | the generated dataset (18,810 payments, 788 attacks) |
| `data/MANIFEST.json` | its row counts and the SHA-256 of the data and of the config that made it |
| `piegen_ml/features.py` | the nine features, defined once; `gateway/internal/risk/model.go` mirrors them |
| `piegen_ml/synth.py` | the generator |
| `piegen_ml/train.py` | split, train, evaluate, export |
| `train.ipynb` | the walk-through with results and the threshold choice |
| `model/eval.json`, `model/pr_curve.png` | the evaluation |

The notebook writes the model to `gateway/internal/risk/model/piegen-risk.json` and 1,000 test payments to `gateway/internal/risk/testdata/parity.csv`; the gateway's tests check that Go computes the same features and the same score for each (they agree to about 1e-16), and the gateway builds the model into its binary (`gateway/internal/risk/gbdt`).

## The data

| Behaviour | Label | What it looks like |
| --- | --- | --- |
| normal | 0 | each agent's own usual amounts, favourite shops and hours, plus legitimate surprises: big purchases, new shops, late orders, retried checkouts |
| injected | 1 | a prompt injection makes the agent pay a new payee, often just under the approval threshold |
| looping | 1 | the agent retries one payment for minutes (the first two attempts are labelled normal) |
| stolen key | 1 | someone else pays new payees near the limits, in a short window, often at night |

Only legitimate payments enter an agent's history, as in the gateway, where history learns from settled payments.

## Results (test agents)

Average precision: model 0.97, rules 0.59. The risk score is the model's probability times 100.

| Score | Precision | Recall | Honest payments flagged per 1,000 |
| --- | --- | --- | --- |
| 40 or more: ask a human | 0.93 | 0.89 | 3.6 |
| above 75: deny | 0.98 | 0.82 | 0.7 |

The thresholds stay at 40 and 75. The rules no longer raise the score; they explain it (the reasons a person sees on an approval), because taking the higher of rules and model gains a point or two of recall but asks about five times as many honest payments. The notebook gives the full reasoning. These figures are from synthetic agents and are optimistic: run the model in shadow on real traffic before trusting them.

![Precision-recall on test agents](model/pr_curve.png)

### Cross-platform checks

The stored CSV and generator configuration must match the manifest exactly. Regenerating the same input twice on one machine must remain byte-for-byte deterministic. For cross-platform comparisons the test permits a single adjacent floating-point value in `log_amount` and `history_log`, since platform implementations of `log1p` can round differently. Every other CSV cell and the header must match exactly.
