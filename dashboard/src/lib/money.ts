const inr = new Intl.NumberFormat('en-IN', { style: 'currency', currency: 'INR' });
const whole = new Intl.NumberFormat('en-IN', { style: 'currency', currency: 'INR', maximumFractionDigits: 0 });

/** Paise as rupees: 123450 -> "₹1,234.50"; whole rupees drop the paise: 16400 -> "₹164". */
export function rupees(paise: number): string {
	return paise % 100 === 0 ? whole.format(paise / 100) : inr.format(paise / 100);
}
