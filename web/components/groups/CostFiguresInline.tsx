import type { CostFigures } from "@/lib/api/groups";
import { fmtTokens, fmtUSD } from "@/lib/costs";

export function CostFiguresInline({ f }: { f: CostFigures }) {
	return (
		<span className="cost-figures">
			<strong>{fmtTokens(f.total_tokens)}</strong>tokens
			<span className="muted">·{f.calls}次调用{f.error_calls > 0 ? `（${f.error_calls}次失败）` : ""}</span>
			{f.usd !== undefined && <span className="muted">·{fmtUSD(f.usd)}</span>}
		</span>
	);
}
