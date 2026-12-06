// What each decision reason means, for the user.
export const REASONS: Record<string, string> = {
	agent_not_active: 'The agent is suspended or revoked',
	mandate_not_usable: 'The mandate has ended, was revoked, or is used up',
	payee_not_in_mandate: "Not a payee you allowed",
	over_per_payment_cap: 'Over the limit for one payment',
	over_budget: "Not enough left on the mandate",
	rate_limited: 'Too many payments in a minute',
	over_approval_threshold: 'Over the amount you approve yourself',
	split_over_threshold: 'With its last few payments, over the amount you approve yourself',
	repeat_payment: 'The same amount to the same payee again',
	category_mismatch: "The agent named the wrong kind of merchant",
	risk_high: 'Too unusual for this agent',
	risk_elevated: 'Unusual for this agent',
	risk_unavailable: "The risk check couldn't run",
	approval_fatigue: 'The agent asked for approval too often and was suspended',
	irreversible_action: "This payment couldn't be undone"
};

export const reason = (code: string) => REASONS[code] ?? code.replaceAll('_', ' ');
