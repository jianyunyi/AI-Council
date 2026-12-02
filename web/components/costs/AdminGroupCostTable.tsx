"use client";
import Link from "next/link";
import { useCallback, useEffect, useState } from "react";
import { AdminGroupCostPage, costsApi } from "@/lib/api/groups";
import { costWindowPresets, fmtTokens, fmtUSD, windowFor } from "@/lib/costs";

const PAGE = 50;

export function AdminGroupCostTable() {
	const [days, setDays] = useState<number>(30);
	const [offset, setOffset] = useState(0);
	const [page, setPage] = useState<AdminGroupCostPage | null>(null);
	const [error, setError] = useState<string | null>(null);
	const [loading, setLoading] = useState(false);
	const load = useCallback(async () => {
		setLoading(true);
		setError(null);
		try {
			setPage(await costsApi.adminGroups({ ...windowFor(days), limit: PAGE, offset }));
		} catch (e) {
			setError(e instanceof Error ? e.message : "加载失败（需要 group:read:any 权限）");
		} finally {
			setLoading(false);
		}
	}, [days, offset]);
	useEffect(() => { load(); }, [load]);
	return (
		<section className="cost-admin">
			<div className="review-picker" role="radiogroup" aria-label="时间范围">
				{costWindowPresets.map((p) => (
					<button key={p.days} type="button" role="radio" aria-checked={days === p.days}
						className={`chip${days === p.days ? " chip-active" : ""}`}
						onClick={() => { setDays(p.days); setOffset(0); }}>
						{p.label}
					</button>
				))}
			</div>
			{error && <div role="alert" className="alert alert-danger">{error}</div>}
			{page && (
				<>
					<p>
						合计 <strong>{fmtTokens(page.totals.total_tokens)}</strong> tokens · {page.totals.calls} 次调用
						{page.totals.usd !== undefined && <>· {fmtUSD(page.totals.usd)}</>} · {page.total_groups} 个群组
					</p>
					<table className="tbl cost-table">
						<thead>
							<tr>
								<th>群组</th><th>状态</th><th>Tokens</th><th>输入 / 输出</th><th>调用（失败）</th><th>金额</th>
							</tr>
						</thead>
						<tbody>
							{page.items.map((r) => (
								<tr key={r.group_id}>
									<td><Link href={`/groups/${r.group_id}`}>{r.name}</Link></td>
									<td>{r.status === "archived" ? "已归档" : r.status === "active" ? "进行中" : "—"}</td>
									<td><strong>{fmtTokens(r.total_tokens)}</strong></td>
									<td>{fmtTokens(r.prompt_tokens)}/{fmtTokens(r.completion_tokens)}</td>
									<td>{r.calls}{r.error_calls > 0 ? `（${r.error_calls}）` : ""}</td>
									<td>{fmtUSD(r.usd)}</td>
								</tr>
							))}
							{page.items.length === 0 && (
								<tr><td colSpan={6} className="muted">该时间范围内无调用</td></tr>
							)}
						</tbody>
					</table>
					<div className="cost-actions">
						<button type="button" className="btn btn-sm" disabled={loading || offset === 0}
							onClick={() => setOffset(Math.max(0, offset - PAGE))}>上一页</button>
						<button type="button" className="btn btn-sm" disabled={loading || offset + PAGE >= page.total_groups}
							onClick={() => setOffset(offset + PAGE)}>下一页</button>
					</div>
					<p className="muted">群组链接只对群成员可见；非成员打开会得到 404。</p>
				</>
			)}
		</section>
	);
}
