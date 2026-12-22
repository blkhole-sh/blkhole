export interface Quote {
	quote: string;
	author: string;
}

export async function getQuote(): Promise<Quote> {
	const res = await fetch("/api/quote");
	if (!res.ok) {
		throw new Error(`HTTP ${res.status}`);
	}
	return (await res.json()) as Quote;
}
