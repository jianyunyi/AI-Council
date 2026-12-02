export function fmtTokens(n: number): string {
	if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`;
	if (n >= 10_000) return `${(n / 1_000).toFixed(1)}K`;
	return n.toLocaleString("en-US");
}

/** USD only exists for priced lines; undefined means "未定价", never $0. */
export function fmtUSD(usd?: number): string {
	if (usd === undefined || usd === null) return "未定价";
	if (usd < 0.01) return `$${usd.toFixed(4)}`;
	return `$${usd.toFixed(2)}`;
}

export const purposeLabel: Record<string, string> = {
	propose: "方案生成",
	propose_repair: "方案修复",
	review: "评审",
	redteam: "红队",
	result_summary: "结果摘要",
};

export function labelPurpose(p: string): string {
	return purposeLabel[p] ?? p;
}

export type CostWindowPreset = 1 | 7 | 30 | 90;

export const costWindowPresets: { days: CostWindowPreset; label: string }[] = [
	{ days: 1, label: "24 小时" },
	{ days: 7, label: "7 天" },
	{ days: 30, label: "30 天" },
	{ days: 90, label: "90 天" },
];

export function windowFor(days: number, now: Date = new Date()): { from: string; to: string } {
	const to = new Date(Math.floor(now.getTime() / 1000) * 1000);
	const from = new Date(to.getTime() - days * 24 * 3600 * 1000);
	const iso = (d: Date) => d.toISOString().replace(/\.\d{3}Z$/, "Z");
	return { from: iso(from), to: iso(to) };
}

export function capPercent(used: number, cap: number): number | null {
	if (!cap || cap <= 0) return null;
	return Math.min(100, Math.round((used / cap) * 100));
}
