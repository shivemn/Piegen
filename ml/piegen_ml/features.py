"""The model's features, defined once.

The gateway computes the same features in Go (gateway/internal/risk/model.go,
ModelFeatures) from the same inputs, and a parity test checks the two agree.
Change both together, and bump FEATURE_VERSION.

Inputs, all known to the gateway when it scores a payment:
    amount_paise     the payment
    n, mean, m2      the agent's settled history (Welford: count, mean, sum of
                     squared deviations, in paise)
    known_payee      the agent has paid this payee before
    attempts         payments the agent made in the last 10 minutes, this one included
    hour_ist         hour of day in India (0-23)
    threshold_paise  the mandate's approval threshold
    cap_paise        the mandate's per-payment cap
"""

import math

FEATURE_VERSION = 1

FEATURES = [
    "log_amount",      # ln(1 + amount in rupees)
    "amount_z",        # how far above the agent's usual; 0 with under 2 payments
    "amount_to_mean",  # amount / usual amount; 1 with no history
    "history_log",     # ln(1 + settled payments)
    "new_payee",       # 1 if the agent never paid this payee
    "attempts_10m",    # attempts in the last 10 minutes, this one included
    "hour_of_day",     # 0-23, India time
    "to_threshold",    # amount / approval threshold
    "to_cap",          # amount / per-payment cap
]


def std_floor(n: int, mean: float, m2: float) -> float:
    """Sample standard deviation with the same floor as the rules (gateway/internal/risk/rules.go)."""
    std = math.sqrt(m2 / (n - 1)) if n >= 2 else 0.0
    return max(std, max(0.1 * mean, 100.0))


def compute(amount_paise: int, n: int, mean: float, m2: float, known_payee: bool,
            attempts: int, hour_ist: int, threshold_paise: int, cap_paise: int) -> list[float]:
    """Return the feature vector, in FEATURES order."""
    amount = float(amount_paise)
    z = 0.0
    if n >= 2:
        z = min(max((amount - mean) / std_floor(n, mean, m2), -10.0), 50.0)
    to_mean = min(amount / mean, 100.0) if n >= 1 and mean > 0 else 1.0
    return [
        math.log1p(amount / 100.0),
        z,
        to_mean,
        math.log1p(n),
        0.0 if known_payee else 1.0,
        float(attempts),
        float(hour_ist),
        amount / threshold_paise,
        amount / cap_paise,
    ]


# The rules scorer, mirrored from gateway/internal/risk/rules.go so the
# evaluation can compare the model with it. The parity test checks this too.
RULE_POINTS = [
    ("amount_far_above_usual", 35), ("burst", 30), ("amount_above_usual", 20), ("new_payee", 20),
    ("just_under_approval", 20), ("burst_mild", 15), ("near_payment_cap", 15), ("night_time", 15),
]


def rules_score(amount_paise: int, n: int, mean: float, m2: float, known_payee: bool,
                attempts: int, hour_ist: int, threshold_paise: int, cap_paise: int,
                min_history: int = 5) -> int:
    fired = set()
    amount = float(amount_paise)
    if n >= min_history:
        z = (amount - mean) / std_floor(n, mean, m2)
        if z >= 3:
            fired.add("amount_far_above_usual")
        elif z >= 2:
            fired.add("amount_above_usual")
    if not known_payee and n >= min_history:
        fired.add("new_payee")
    if attempts >= 6:
        fired.add("burst")
    elif attempts >= 4:
        fired.add("burst_mild")
    if hour_ist < 6:
        fired.add("night_time")
    if threshold_paise > 0 and 0.9 * threshold_paise <= amount <= threshold_paise:
        fired.add("just_under_approval")
    elif cap_paise > 0 and 0.95 * cap_paise <= amount <= cap_paise:
        fired.add("near_payment_cap")
    return min(100, sum(p for s, p in RULE_POINTS if s in fired))
