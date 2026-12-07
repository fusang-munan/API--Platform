"""Exercise teacher model controls in a built SPA using only mocked requests."""

import argparse
import json
import re
from pathlib import Path
from urllib.parse import urlsplit

from playwright.sync_api import expect, sync_playwright


ORIGIN = "https://nebula-beichen-fixture.test"
MODEL_PAGE = "/teacher/models"
TEACHER = "/api/v1/teacher"
BEICHEN = f"{TEACHER}/providers/north/beichen"
TIME = "2026-12-04T02:00:00Z"
KEY = {"credential_id": "classroom", "label": "教学渠道", "status": "active"}


def stable_route():
    protocol = "openai_responses"
    return {
        "binding_id": "binding-manual", "credential_id": KEY["credential_id"], "group_id": 7,
        "priority": 1, "credential_revision": TIME, "evidence_since": TIME,
        "route_ref": "route-manual", "protocol": protocol, "dispatch_eligible": True,
        "probe_state": "passed", "probe_checked_at": TIME, "stable": True, "reason_codes": [],
        "quote": {
            "protocol": protocol, "route_ref": "route-manual", "quote_version": "quote-manual",
            "quoted_at": TIME, "effective_at": TIME, "valid_until": None, "source": "manual",
            "unit": "credits_per_million_tokens", "price_status": "quoted",
            "bands": [{"min_input_tokens": 0, "max_input_tokens": None, "rates": {"input": "0", "output": "0"}}],
        },
    }


def overview():
    route = stable_route()
    ready = {"state": "available", "message": "已核实"}
    primary = {
        **KEY, "catalog_last_success": TIME,
        "health": {
            "available_dimensions": 3, "credential": ready, "pricing": ready, "catalog": ready,
            "probe": {"state": "unavailable", "message": "1/2 个模型至少有一个协议通过"},
        },
    }
    syncing = {
        "credential_id": "syncing", "label": "待同步渠道", "status": "active",
        "health": {
            "available_dimensions": 3, "credential": ready, "pricing": ready, "probe": ready,
            "catalog": {"state": "pending", "message": "等待同步当前 Key 的模型目录"},
        },
    }
    return {
        "credentials": [primary, syncing], "comparison": [], "models": [], "datasets": [],
        "website_directory": {"state": "fresh", "last_success": TIME, "last_error": None},
        "catalog_differences": [],
        "model_catalog": [
            {"model": "lab/manual", "school_status": "active", "published": True, "credential_ids": ["classroom"],
             "catalog_state": "key_listed", "student_offer_routes": [route]},
            {"model": "lab/pending", "school_status": "pending_configuration", "published": False,
             "activation": "ready", "catalog_state": "key_listed", "student_offer_routes": []},
            {"model": "lab/degraded", "school_status": "active", "published": True, "catalog_state": "published_unavailable",
             "student_offer_routes": [{**route, "stable": False, "probe_state": "failed", "reason_codes": ["probe_degraded"]}]},
            {"model": "lab/history", "retired": True, "historical_channels": ["原渠道"]},
        ],
    }


def mock_requests(context, dist, requests, unexpected, state):
    quote = stable_route()["quote"]
    fixtures = {
        ("POST", "/api/v1/auth/refresh"): {
            "access_token": "fixture-session", "identity": "teacher", "identities": ["teacher"],
            "user": {"id": "teacher-1", "name": "测试教师", "email": "teacher@example.test", "role": "teacher", "status": "active"},
        },
        ("GET", f"{TEACHER}/providers"): [{
            "id": "north", "name": "测试北辰", "base_url": "https://api.beichenapi.com", "status": "active", "credentials": [],
        }],
        ("GET", f"{TEACHER}/models"): [{
            "provider_id": "north", "model_id": "lab/manual", "display_name": "lab/manual",
            "status": "active", "route_ready": True, "addable": True,
            "student_offers": {
                "model_id": "lab/manual", "scope": "school_reference", "status": "stable",
                "recommended_protocol": quote["protocol"], "quotes": [quote],
            },
        }],
        ("GET", f"{BEICHEN}/keys"): {
            "status": "stale", "last_seen": TIME,
            "keys": [{"id": 1, "name": "官网测试 Key", "group_name": "教学分组", "group_id": 7, "rate": "1",
                      "status": "active", "enabled": True, "credential_id": "classroom", "match_status": "matched"}],
        },
        ("GET", f"{TEACHER}/model-usage"): {"totals": {"credits": "12.25", "tokens": 180}, "models": [], "students": [], "keys": []},
    }

    def respond(route):
        target = urlsplit(route.request.url)
        endpoint = (route.request.method, target.path)
        if f"{target.scheme}://{target.netloc}" == ORIGIN:
            if target.path.startswith("/api/v1/teacher/"):
                requests.append(endpoint)
            if endpoint == ("GET", BEICHEN):
                if state["deny_overview"]:
                    return route.fulfill(status=403, json={"error": {"code": "FORBIDDEN", "message": "无权限"}})
                return route.fulfill(json={"data": overview()})
            if endpoint in fixtures:
                return route.fulfill(json={"data": fixtures[endpoint]})
            if endpoint == ("GET", "/api/v1/events"):
                return route.fulfill(content_type="text/event-stream", body="event: ready\ndata: {}\n\n")
            if route.request.method == "GET" and not target.path.startswith("/api/"):
                asset = "index.html" if target.path == MODEL_PAGE else target.path.lstrip("/")
                path = (dist / asset).resolve()
                if path.is_relative_to(dist) and path.is_file():
                    return route.fulfill(path=path)
        unexpected.append(endpoint)
        route.abort()

    context.route("**/*", respond)


def tab_to(page, target):
    for _ in range(45):
        if target.evaluate("(element) => element === document.activeElement"):
            return
        page.keyboard.press("Tab")
    raise AssertionError(f"Tab could not reach {target}")


def escape_dialog(page, dialog, opener):
    expect(dialog).to_be_visible()
    geometry = dialog.evaluate("""(el) => {
        const {left, top, right, bottom} = el.getBoundingClientRect()
        return {left, top, right, bottom, width: innerWidth, height: innerHeight}
    }""")
    assert geometry["left"] >= 0 and geometry["right"] <= geometry["width"] + 1, geometry
    assert geometry["top"] >= 0 and geometry["bottom"] <= geometry["height"] + 1, geometry
    page.keyboard.press("Tab")
    assert dialog.evaluate("(el) => el.contains(document.activeElement)")
    page.keyboard.press("Escape")
    expect(dialog).to_have_count(0)
    expect(opener).to_be_focused()


def assert_no_page_overflow(page):
    assert page.evaluate("document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1")


def exercise(page, requests, state, screenshots, width):
    page.goto(ORIGIN + MODEL_PAGE + "?provider_id=north")
    region = page.get_by_role("region", name="北辰模型目录")
    available = region.get_by_role("button", name=re.compile(r"^可使用\s+1$"))
    unavailable = region.get_by_role("button", name=re.compile(r"^暂不可使用\s+2$"))
    diagnostics = region.locator(".model-diagnostics > summary")
    expect(available).to_have_attribute("aria-pressed", "true")
    expect(region.get_by_text("输入 0 · 输出 0")).to_be_visible()
    expect(region.get_by_text("12.25", exact=True)).to_be_visible()
    expect(region.get_by_role("button", name="同步北辰数据")).to_have_count(0)
    expect(region.get_by_role("button", name="一键启用")).to_have_count(0)
    expect(region.get_by_text("Key 实际发现", exact=False)).to_be_hidden()
    summary = diagnostics.locator(".diagnostic-overview-compact" if width < 600 else ".diagnostic-overview-full")
    expect(summary).to_be_visible()
    expect(summary).to_contain_text("1 自动重试" if width < 600 else "1 个渠道自动重试中")
    assert diagnostics.evaluate("(el) => el.getBoundingClientRect().height <= 32"), diagnostics.inner_text()
    expect(region.get_by_role("region", name="待同步渠道 渠道诊断")).to_have_count(0)
    expect(region.locator(".model-table")).to_have_css("display", "block" if width < 500 else "table")
    baseline = list(requests)
    assert_no_page_overflow(page)
    if screenshots:
        page.screenshot(path=screenshots / f"models-{width}.png", animations="disabled")

    tab_to(page, unavailable)
    page.keyboard.press("Space")
    expect(unavailable).to_have_attribute("aria-pressed", "true")
    expect(region.get_by_text("探活异常，线路短时降级", exact=True)).to_be_visible()
    expect(region.locator("[data-model='lab/manual']")).to_have_count(0)
    batch = region.get_by_role("button", name="一键启用")
    tab_to(page, diagnostics)
    page.keyboard.press("Enter")
    channel = region.get_by_role("region", name="待同步渠道 渠道诊断")
    pending = channel.locator("details.diagnostic-group > summary")
    expect(pending).to_have_text("后台自动处理中（1）")
    expect(channel.get_by_text("等待同步当前 Key 的模型目录")).to_be_hidden()
    pending.focus()
    page.keyboard.press("Space")
    expect(channel.get_by_text("等待同步当前 Key 的模型目录")).to_be_visible()
    page.keyboard.press("Space")
    expect(channel.get_by_text("等待同步当前 Key 的模型目录")).to_be_hidden()
    issue_list = region.get_by_role("list", name="全局诊断")
    expect(issue_list.get_by_text("官网 Key 清单待刷新")).to_be_visible()
    keys_action = issue_list.get_by_role("button", name="查看官网 Key 清单")
    diagnostics.focus()
    tab_to(page, keys_action)
    page.keyboard.press("Enter")
    keys_table = region.get_by_role("region", name="官网 Key 清单表")
    expect(keys_table).to_be_visible()
    expect(region.get_by_text("Key 实际发现", exact=False)).to_be_hidden()
    assert_no_page_overflow(page)
    if width < 500:
        tab_to(page, keys_table)
        assert keys_table.evaluate("(el) => el.scrollWidth > el.clientWidth")
        page.keyboard.press("ArrowRight")
        page.wait_for_function("document.activeElement.scrollLeft > 0")
    assert list(requests) == baseline, requests
    if screenshots:
        diagnostics.scroll_into_view_if_needed()
        page.screenshot(path=screenshots / f"diagnostics-{width}.png", animations="disabled")

    batch.focus()
    page.keyboard.press("Enter")
    batch_dialog = page.get_by_role("dialog", name="一键启用当前筛选模型")
    expect(batch_dialog.get_by_text("lab/pending", exact=True)).to_be_visible()
    escape_dialog(page, batch_dialog, batch)

    row = region.locator("[data-model='lab/pending']")
    detail = row.locator("summary").first
    tab_to(page, detail)
    page.keyboard.press("Enter")
    pricing = row.get_by_role("button", name="定价 lab/pending")
    tab_to(page, pricing)
    before_pricing = len(requests)
    page.keyboard.press("Enter")
    escape_dialog(page, page.get_by_role("dialog", name="lab/pending · 价格设置"), pricing)
    assert ("GET", BEICHEN) in requests[before_pricing:], requests

    search = page.get_by_role("textbox", name="搜索")
    search.fill("missing-model")
    expect(region.get_by_text("当前分组没有匹配型号")).to_be_visible()
    expect(region.get_by_role("button", name="一键启用")).to_have_count(0)
    search.fill("")
    assert_no_page_overflow(page)

    history = page.get_by_role("button", name=re.compile(r"^已作废（1）$"))
    history.focus()
    page.keyboard.press("Enter")
    retired = page.get_by_role("region", name="已作废型号")
    expect(retired.get_by_text("lab/history")).to_be_visible()
    usage = retired.get_by_role("button", name="查看 lab/history 的历史用量")
    tab_to(page, usage)
    page.keyboard.press("Enter")
    escape_dialog(page, page.get_by_role("dialog", name="北辰 · 用量明细"), usage)

    page.get_by_role("button", name="全部模型").focus()
    page.keyboard.press("Enter")
    tab_to(page, available)
    page.keyboard.press("Space")
    stable_row = region.locator("[data-model='lab/manual']")
    stable_detail = stable_row.locator("summary").first
    tab_to(page, stable_detail)
    page.keyboard.press("Enter")
    tiers = stable_row.get_by_role("button", name="查看档位")
    tab_to(page, tiers)
    page.keyboard.press("Enter")
    tier_dialog = page.get_by_role("dialog", name="lab/manual · 计价档位")
    expect(tier_dialog.get_by_role("heading", name="OpenAI Responses · 教学渠道 · 手动价")).to_be_visible()
    escape_dialog(page, tier_dialog, tiers)

    state["deny_overview"] = True
    page.reload()
    expect(region.get_by_role("alert")).to_contain_text("权限")
    expect(region.locator("[data-model]")).to_have_count(0)
    expect(region.get_by_role("button", name="一键启用")).to_have_count(0)
    state["deny_overview"] = False
    retry = region.get_by_role("button", name="重新读取模型")
    retry.focus()
    page.keyboard.press("Enter")
    expect(available).to_be_focused()
    assert all(method == "GET" for method, _ in requests), requests
    return len(requests)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--dist", required=True, type=Path)
    parser.add_argument("--screenshots", type=Path)
    args = parser.parse_args()
    dist = args.dist.resolve()
    if not (dist / "index.html").exists():
        parser.error(f"Missing frontend build: {dist}")
    if args.screenshots:
        args.screenshots.mkdir(parents=True, exist_ok=True)

    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(channel="chrome", args=[
            "--disable-background-networking", "--disable-component-update", "--proxy-server=http://127.0.0.1:1",
            "--proxy-bypass-list=<-loopback>", "--host-resolver-rules=MAP * ~NOTFOUND",
        ])
        cases = ((width, height, motion) for width, height in [(375, 812), (1280, 900)]
                 for motion in ("reduce", "no-preference"))
        for width, height, motion in cases:
            context = browser.new_context(viewport={"width": width, "height": height}, locale="zh-CN",
                                          timezone_id="Asia/Shanghai", service_workers="block", reduced_motion=motion)
            try:
                requests, unexpected, errors = [], [], []
                state = {"deny_overview": False}
                mock_requests(context, dist, requests, unexpected, state)
                page = context.new_page()
                page.set_default_timeout(5_000)
                page.on("pageerror", lambda error: errors.append(str(error)))
                count = exercise(page, requests, state, args.screenshots if motion == "reduce" else None, width)
                assert not errors, errors
                assert not unexpected, unexpected
                report = {"width": width, "height": height, "motion": motion, "read_requests": count, "writes": 0, "status": "passed"}
                print(json.dumps(report), flush=True)
            finally:
                context.close()
        print(f"Chrome {browser.version}", flush=True)
        browser.close()


if __name__ == "__main__":
    main()
