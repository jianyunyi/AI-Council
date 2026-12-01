"use client";
import { AdminGroupCostTable } from "@/components/costs/AdminGroupCostTable";

export default function CostsPage() {
	return (
		<section className="group-ui">
			<header className="page-head">
				<div>
					<h1>成本</h1>
					<p>所有群组的模型调用用量（只读）。以 Token 为主；金额仅对已配置价格的模型显示。</p>
				</div>
			</header>
			<AdminGroupCostTable />
		</section>
	);
}
