"use client";
import { useCallback, useEffect, useState } from "react";
import { costsApi, GroupCostReport } from "@/lib/api/groups";
import { capPercent, costWindowPresets, fmtTokens, labelPurpose, windowFor } from "@/lib/costs";
import { CostFiguresInline } from "./CostFiguresInline";

export function GroupCostPanel({ groupId }: { groupId: string }) {
	const [open, setOpen] = useState(false);
	const [days, setDays] = useState<number>(30);
	const [rep, setRep] = useState<GroupCostReport | null>(null);
	const [loading, setLoading] = useState(false);
	const [error, setError] = useState<string | null>(null);
	const load = useCallback(async () => {
		setLoading(true);
		setError(null);
		try {
			setRep(await costsApi.group(groupId, windowFor(days)));
		} catch (e) {
			setError(e instanceof Error ? e.message : "加载成本失败");
		} finally {
			setLoading(false);
		}
	}, [groupId, days]);
	useEffect(() => {
		if (open) load();
	}, [open, load]);
	const pct = rep ? capPercent(rep.budget.lifetime_tokens, rep.budget.token_cap) : null;
	return (
		<section className="cost-panel">
			<button type="button" className="btn btn-sm" onClick={() => setOpen((v) => !v)} aria-expanded={open}>
				{open ? "▾" : "▸"} 成本
			</button>
			{open && (
				<div className="cost-body">
					<div className="review-picker" role="radiogroup" aria-label="时间范围">
						{costWindowPresets.map((p) => (
							<button key={p.days} type="button" role="radio" aria-checked={days === p.days}
								className={`chip${days === p.days ? " chip-active" : ""}`} onClick={() => setDays(p.days)}>
								{p.label}
							</button>
						))}
					</div>
					{error && <div role="alert" className="alert alert-danger">{error}</div>}
					{loading && !rep && <p className="muted">加载中…</p>}
					{rep && (
						<>
							<p><CostFiguresInline f={rep.totals} /></p>
							{rep.budget.token_cap > 0 ? (
								<p className="muted">
									Token 上限：{fmtTokens(rep.budget.lifetime_tokens)}/{fmtTokens(rep.budget.token_cap)}（累计{pct}%）
								</p>
							) : (
								<p className="muted">未设置 Token 上限 · 累计{fmtTokens(rep.budget.lifetime_tokens)}</p>
							)}
							<h4>按模型</h4>
							<ul className="cost-list">
								{rep.by_model.map((l) => (
									<li key={l.key}>
										<span className="cost-label">{l.label}</span>
										{l.detail && <span className="muted">{l.detail}</span>}
										<div><CostFiguresInline f={l} /></div>
									</li>
								))}
								{rep.by_model.length === 0 && <li className="muted">该时间范围内无调用</li>}
							</ul>
							<h4>按用途</h4>
							<ul className="cost-list">
								{rep.by_purpose.map((l) => (
									<li key={l.key}>
										<span className="cost-label">{labelPurpose(l.key)}</span>
										<div><CostFiguresInline f={l} /></div>
									</li>
								))}
							</ul>
							<h4>按需求</h4>
							<ul className="cost-list">
								{rep.by_requirement.map((l) => (
									<li key={l.key || "none"}>
										<span className="cost-label">{l.label}</span>
										<div><CostFiguresInline f={l} /></div>
									</li>
								))}
							</ul>
							{rep.requirements_truncated && <p className="muted">仅显示用量最高的 50 个需求。</p>}
							<p className="muted">金额仅对已配置价格的模型显示；其余以 Token 计。</p>
						</>
					)}
				</div>
			)}
		</section>
	);
}
