import { expect, test, type Page } from "@playwright/test";

const token = `s_${"b".repeat(64)}`;
const assistant = { assistantId: "qa-p2", name: "QA-P2", description: "隔离仓库验收", brainDeviceId: "brain-fixture", status: "ready", permissionMode: "full", unreadCount: 0 };
const messages = [
	{ id: "repo-merge", role: "assistant", kind: "authorization", text: "合并请求", cardJSON: JSON.stringify({ authorizationId: "repo-merge", actionType: "repo:squash_merge", repo: "sandbox/repository", pullRequest: 27, headSha: "0123456789abcdef0123456789abcdef01234567", expiresAt: "2099-11-28T12:00:00Z", cardState: "pending" }), createdAt: "2026-11-28T10:00:00Z" },
	{ id: "repo-release", role: "assistant", kind: "authorization", text: "发布请求", cardJSON: JSON.stringify({ authorizationId: "repo-release", b7: true, actionType: "repo:create_tag", tag: "v0.3.0", target: "0123456789abcdef0123456789abcdef01234567", notice: "批准后将在 GitHub 上发布正式 release", commandSnippet: "gh release create v0.3.0", expiresAt: "2099-11-28T12:00:00Z", cardState: "pending" }), createdAt: "2026-11-28T10:01:00Z" },
	{ id: "repo-attachment", role: "assistant", kind: "authorization", text: "附件发布请求", cardJSON: JSON.stringify({ authorizationId: "repo-attachment", b7: true, actionType: "repo:create_tag", tag: "v0.3.1", rejectOnly: true, commandSnippet: "gh release create v0.3.1 asset.zip", expiresAt: "2099-11-28T12:00:00Z", cardState: "pending" }), createdAt: "2026-11-28T10:02:00Z" },
];
const rules = [
	{ id: "repo-rule", assistantId: assistant.assistantId, actionType: "repo:squash_merge", deviceId: "", cwd: "", repo: "sandbox/repository", host: "brain-fixture", createdAt: "2026-11-28T10:00:00Z" },
	{ id: "legacy-rule", assistantId: assistant.assistantId, actionType: "request_authorization:squash_merge", deviceId: "execution-fixture", cwd: "/work", repo: "", host: "", createdAt: "2026-11-28T09:00:00Z" },
];

async function openRepositoryCards(page: Page) {
	const decisions: Record<string, unknown>[] = [];
	await page.clock.setFixedTime(new Date("2026-11-28T10:03:00Z"));
	await page.route("**/api/auth/status", route => route.fulfill({ contentType: "application/json", body: JSON.stringify({ mode: "passkey", authenticated: true, enrollmentRequired: false, puck: { state: "ready" } }) }));
	await page.route("http://127.0.0.1:4173/", async route => {
		const response = await route.fetch();
		await route.fulfill({ response, body: (await response.text()).replace("__ARIEL_WEB_AUTH__", "passkey") });
	});
	await page.routeWebSocket("**/ws", socket => socket.onMessage(raw => {
		const request = JSON.parse(String(raw));
		if (request.type === "hello") {
			socket.send(JSON.stringify({ type: "hello.ok", v: 1, connectionId: "repo-fixture", relayEpoch: "repo-fixture", sessionToken: token }));
			return;
		}
		if (request.type !== "request") return;
		let data: Record<string, unknown> = {};
		if (request.method === "device.list") data = { devices: [{ deviceId: "brain-fixture", deviceName: "隔离大脑", agentOnline: true, codexReady: true, capabilities: { puckBrainReady: true } }] };
		if (request.method === "thread.list") data = { threads: [], nextCursor: "" };
		if (request.method === "puck.list") data = { assistants: [assistant] };
		if (request.method === "puck.history") data = { messages };
		if (request.method === "puck.authorization.rule.list") data = { rules };
		if (request.method === "puck.read") data = { unreadCount: 0 };
		if (request.method === "puck.authorization.decide") {
			decisions.push(request.params);
			data = { state: request.params.decision === "reject" ? "rejected" : "approved" };
		}
		socket.send(JSON.stringify({ type: "response", v: 1, requestId: request.requestId, outcome: "accepted", data }));
	}));
	await page.goto("/");
	await page.getByRole("button", { name: "打开 Puck" }).click();
	await expect(page.locator('[data-message-id="repo-merge"]')).toBeVisible();
	return decisions;
}

test.describe("Puck repository authorization cards", () => {
	test.use({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, colorScheme: "dark" });

	test("renders repository scope, B7 restrictions and mobile geometry", async ({ page }) => {
		const decisions = await openRepositoryCards(page);
		const merge = page.locator('[data-message-id="repo-merge"]');
		await expect(merge).toContainText("仓库 sandbox/repository · squash merge · PR #27 · head 0123456");
		await expect(merge).toContainText("合并和打 tag 一律需要规则或你的确认（Full Access 也一样）");
		await expect(merge.getByRole("button", { name: "以后都允许" })).toBeVisible();
		const release = page.locator('[data-message-id="repo-release"]');
		await expect(release).toContainText("Full 模式下执行层检测只是尽力而为");
		await expect(release).toContainText("批准后将在 GitHub 上发布正式 release");
		await expect(release.getByRole("button", { name: "以后都允许" })).toHaveCount(0);
		const attachment = page.locator('[data-message-id="repo-attachment"]');
		await expect(attachment.getByRole("button", { name: "拒绝" })).toBeVisible();
		await expect(attachment.getByRole("button", { name: "仅这一次允许" })).toHaveCount(0);
		for (const card of [merge, release, attachment]) {
			expect(await card.evaluate(element => element.scrollWidth <= element.clientWidth + 1)).toBe(true);
			const box = await card.boundingBox();
			expect(box).not.toBeNull();
			expect(box!.x).toBeGreaterThanOrEqual(0);
			expect(box!.x + box!.width).toBeLessThanOrEqual(391);
		}
		await merge.getByRole("button", { name: "仅这一次允许" }).click();
		expect(decisions).toEqual([{ assistantId: assistant.assistantId, authorizationId: "repo-merge", decision: "approve_once" }]);
		await expect(merge).toContainText("已批准，等待执行");
		await merge.scrollIntoViewIfNeeded();
		await expect(page).toHaveScreenshot("puck-repo-authorization-390-dark.png", { animations: "disabled", caret: "hide" });
	});

	test("shows repository host, creation time and legacy rule warning", async ({ page }) => {
		await openRepositoryCards(page);
		await page.getByRole("button", { name: "查看助理信息" }).click();
		const panel = page.locator(".puck-info");
		await expect(panel).toHaveClass(/mobile-open/);
		await expect(panel.locator(".puck-authorization-rules")).toContainText("sandbox/repository");
		await expect(panel.locator(".puck-authorization-rules")).toContainText("创建于主机 brain-fixture");
		await expect(panel.locator(".puck-authorization-rules time").first()).toHaveAttribute("datetime", "2026-11-28T10:00:00Z");
		await expect(panel.getByText("旧规则，不再放行合并")).toBeVisible();
		await panel.getByText("旧规则，不再放行合并").scrollIntoViewIfNeeded();
		expect(await panel.evaluate(element => element.scrollWidth <= element.clientWidth + 1)).toBe(true);
		await expect(panel).toHaveScreenshot("puck-repo-rules-390-dark.png", { animations: "disabled", caret: "hide" });
	});
});
