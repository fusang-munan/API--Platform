"""Exercise teacher model controls in a built SPA using only mocked requests."""

import argparse
import json
import re
from datetime import datetime, timedelta
from pathlib import Path
from urllib.parse import urlsplit

from playwright.sync_api import expect, sync_playwright


ORIGIN = "https://nebula-beichen-fixture.test"
MODEL_PAGE = "/teacher/models"
TEACHER = "/api/v1/teacher"
BEICHEN = f"{TEACHER}/providers/north/beichen"
TIME = "2026-12-04T02:00:00Z"
KEY = {"credential_id": "classroom", "label": "教学渠道", "status": "active"}
PROBE_RUN = {"state": "queued", "started_at": None, "finished_at": None, "error_code": None}


def probe_failure_time(index):
    return (datetime.fromisoformat(TIME.rstrip("Z")) + timedelta(minutes=index)).isoformat() + "Z"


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
    grace = {**route, "stable": False, "probe_grace": True, "reason_codes": ["probe_degraded"],
             "quote": {**route["quote"], "probe_grace": True}}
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
             "catalog_state": "key_listed", "student_offer_routes": [grace]},
            {"model": "lab/pending", "school_status": "pending_configuration", "published": False,
             "activation": "ready", "catalog_state": "key_listed", "student_offer_routes": []},
            {"model": "lab/degraded", "school_status": "active", "published": True, "catalog_state": "published_unavailable",
             "student_offer_routes": [{**route, "stable": False, "reason_codes": ["price_expired"], "quote": None}]},
            {"model": "lab/history", "retired": True, "historical_channels": ["原渠道"]},
        ],
    }


def review_overview():
    payload = overview()
    payload.update(models=None, comparison=None)
    ready = {"state": "available", "message": "已核实"}
    pending = {"state": "pending", "message": "等待同步当前 Key 的模型目录"}
    payload["credentials"] = [
        {"credential_id": channel, "label": channel, "status": "active",
         "prices_last_success": "2026-12-07T03:22:00Z" if channel == "G3" else None,
         "health": None if channel == "Gemini" else {
             "available_dimensions": 3, "credential": ready, "catalog": pending, "pricing": ready, "probe": ready,
         }}
        for channel in ("CC1", "G3", "Gemini", "GM1")
    ]
    payload["datasets"] = [{"credential_id": "G3", "kind": "prices", "effective_multiplier": None, "last_success": ""}]
    payload["website_directory"] = {"state": None, "last_success": None, "last_error": None}
    payload["catalog_differences"] = [{
        "credential_id": "Gemini", "label": "Gemini", "state": "compared", "group_id": 7,
        "checked_at": None, "website_only": None, "key_only": None,
    }]
    payload["model_catalog"][0]["credential_ids"] = ["Gemini"]
    payload["model_catalog"][0]["student_offer_routes"][0]["credential_id"] = "Gemini"
    payload["model_catalog"][2].update(price_state="confirmed", price_covered=True)
    payload["model_catalog"][2]["student_offer_routes"][0].update(credential_id="Gemini", reason_codes=None)
    return payload


def review_probe_overview():
    payload = overview()
    ready = {"state": "available", "message": "已核实"}
    model = "lab/rate-limited"
    payload["credentials"] = [{
        "credential_id": "Gemini", "label": "Gemini", "status": "active", "model_count": 6,
        "health": {"available_dimensions": 3, "credential": ready, "catalog": ready, "pricing": ready,
                   "probe": {"state": "unavailable", "message": "0/6 个模型至少有一个协议通过"}},
    }]
    payload["probe_run"] = PROBE_RUN
    payload["model_catalog"] = [{
        "model": model, "school_status": "active", "published": True, "catalog_state": "key_listed",
        "credential_ids": ["Gemini"],
        "student_offer_routes": [{
            **stable_route(), "credential_id": "Gemini", "dispatch_eligible": False, "probe_state": "failed",
            "stable": False, "reason_codes": ["probe_failed"], "quote": None,
        }],
        "bound_routes": [{
            "school_model": model, "upstream_model": model, "credential_id": "Gemini", "credential_label": "Gemini",
            "priority": 1, "published": True, "key_enabled": True, "group_id": 7, "group_status": "assigned",
            "binding_ready": True, "catalog_state": "key_listed", "price_state": "confirmed", "price_covered": True,
            "protocol": "openai_responses", "probe_state": "failed",
            "probe": {"checked_at": TIME, "status_code": 429, "error_code": "rate_limited"},
        }],
    }, *[
        {"model": f"lab/unpublished-{index}", "school_status": "pending_configuration", "published": False,
         "catalog_state": "key_listed", "credential_ids": ["Gemini"]}
        for index in range(5)
    ]]
    return payload


def mock_requests(context, dist, requests, unexpected, state):
    quote = {**stable_route()["quote"], "probe_grace": True}
    role = "student" if state.get("student") else "teacher"
    offers = {
        "model_id": "lab/manual", "scope": "school_reference", "status": "stable",
        "recommended_protocol": quote["protocol"], "quotes": [quote],
    }
    fixtures = {
        ("POST", "/api/v1/auth/refresh"): {
            "access_token": "fixture-session", "identity": role, "identities": [role],
            "user": {"id": role + "-1", "name": "测试账号", "email": "account@example.test", "role": role, "status": "active"},
        },
        ("GET", f"{TEACHER}/providers"): [{
            "id": "north", "name": "测试北辰", "base_url": "https://api.beichenapi.com", "status": "active", "credentials": [],
        }],
        ("GET", f"{TEACHER}/models"): [{
            "provider_id": "north", "model_id": "lab/manual", "display_name": "lab/manual",
            "status": "active", "route_ready": True, "addable": True,
            "student_offers": offers,
        }],
        ("GET", f"{BEICHEN}/keys"): state.get("website_keys", {
            "status": "stale", "last_seen": TIME,
            "keys": [{"id": 1, "name": "官网测试 Key", "group_name": "教学分组", "group_id": 7, "rate": "1",
                      "status": "active", "enabled": True, "credential_id": "classroom", "match_status": "matched"}],
        }),
        ("GET", f"{TEACHER}/model-usage"): {"totals": {"credits": "12.25", "tokens": 180}, "models": [], "students": [], "keys": []},
    }
    student_path = "/api/v1/student"
    if state.get("student"):
        mentor = {"id": "mentor-1", "name": "测试导师"}
        item = {"model_id": "lab/manual", "school_model_id": "school-1", "display_name": "宽限样例",
                "allowed_projects": [], "raw_entry": {"addable": True, "student_offers": offers}}
        fixtures.update({
            ("GET", student_path + "/model-catalog"): {"items": [item], "total": 1, "directory": {"models": [item]}},
            ("GET", student_path + "/organizations"): [{"id": "org-1", "name": "测试院系", "status": "active"}],
            ("GET", student_path + "/organizations/org-1/projects"): [
                {"id": "project-1", "name": "测试项目", "status": "active", "organization_id": "org-1",
                 "has_mentor": True, "can_apply": True, "mentors": [mentor]}],
            ("POST", student_path + "/model-applications"): {"status": "pending_mentor", "mentor": mentor},
        })
    if "probes" in state:
        fixtures[("GET", f"{BEICHEN}/probes")] = state["probes"]

    def respond(route):
        target = urlsplit(route.request.url)
        endpoint = (route.request.method, target.path)
        if f"{target.scheme}://{target.netloc}" == ORIGIN:
            if target.path.startswith(("/api/v1/teacher/", "/api/v1/student/")):
                requests.append(endpoint)
            if endpoint == ("GET", BEICHEN):
                if state["deny_overview"]:
                    return route.fulfill(status=403, json={"error": {"code": "FORBIDDEN", "message": "无权限"}})
                return route.fulfill(json={"data": state.get("overview", overview)()})
            if endpoint in fixtures:
                if endpoint == ("POST", student_path + "/model-applications"):
                    assert route.request.post_data_json == {
                        "school_model_id": "school-1", "project_id": "project-1", "mentor_id": "mentor-1"}
                return route.fulfill(json={"data": fixtures[endpoint]})
            if endpoint == ("GET", "/api/v1/events"):
                return route.fulfill(content_type="text/event-stream", body="event: ready\ndata: {}\n\n")
            if route.request.method == "GET" and not target.path.startswith("/api/"):
                asset = "index.html" if target.path in (MODEL_PAGE, "/student/models") else target.path.lstrip("/")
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
    expect(region.locator("[data-testid='model-group-probe-grace']")).to_have_text("宽限中 · 探活短时异常")
    expect(region.get_by_text("输入 0 · 输出 0")).to_be_visible()
    expect(region.get_by_text("12.25", exact=True)).to_be_visible()
    expect(region.get_by_role("button", name="同步北辰数据")).to_have_count(0)
    expect(region.get_by_role("button", name="一键启用")).to_have_count(0)
    expect(region.get_by_text("Key 实际发现", exact=False)).to_be_hidden()
    summary = diagnostics.locator(".diagnostic-overview-compact" if width < 600 else ".diagnostic-overview-full")
    expect(summary).to_be_visible()
    expect(summary).to_contain_text("1 重试" if width < 600 else "1 个渠道自动重试中")
    expect(diagnostics).to_have_attribute("aria-label", re.compile(r"1 个渠道自动重试中"))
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
    expect(region.get_by_text("报价已过期", exact=True)).to_be_visible()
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


def exercise_default_summary(page, requests, screenshots, width):
    page.goto(ORIGIN + MODEL_PAGE)
    region = page.get_by_role("region", name="北辰模型目录")
    diagnostic = region.locator(".model-diagnostics > summary")
    full = "诊断信息 1 个渠道需要处理 · 3 个渠道自动重试中 · 1 项全局问题待处理"
    expect(diagnostic).to_have_accessible_name(full)
    expect(region.get_by_role("region", name="Gemini 渠道诊断")).to_have_count(0)
    summary_text = diagnostic.locator(".diagnostic-overview-compact" if width < 600 else ".diagnostic-overview-full")
    if width < 600:
        expect(summary_text).to_have_text("1 待办 · 3 重试 · 1 全局")
    else:
        expect(summary_text).to_have_text(full.removeprefix("诊断信息 "))
    expect(summary_text).to_be_visible()
    assert summary_text.evaluate("""element => {
        const range = document.createRange()
        range.selectNodeContents(element)
        const lines = [...range.getClientRects()]
        return lines.length === 1 && lines[0].right <= element.closest('summary').getBoundingClientRect().right + 1
    }"""), summary_text.inner_text()
    assert diagnostic.evaluate("(el) => el.getBoundingClientRect().height <= 32"), diagnostic.inner_text()
    assert_no_page_overflow(page)
    if screenshots:
        diagnostic.screenshot(path=screenshots / f"default-summary-{width}.png", animations="disabled")

    diagnostic.focus()
    page.keyboard.press("Enter")
    gemini = region.get_by_role("region", name="Gemini 渠道诊断")
    expect(gemini.get_by_text("渠道健康状态待核实", exact=True).last).to_be_visible()
    expect(gemini.get_by_text("目录差异清单缺少证据，待核实", exact=True)).to_be_visible()
    expect(region.get_by_role("region", name="G3 渠道诊断")).to_contain_text("报价最近成功 12/07 11:22")
    global_list = region.get_by_role("list", name="全局诊断")
    expect(global_list.get_by_text("官网目录状态待确认", exact=True)).to_be_visible()
    global_list.get_by_role("button", name="查看官网目录").click()
    catalog = region.get_by_role("region", name="官网目录", exact=True)
    expect(catalog.get_by_role("combobox", name="选择要同步的渠道 Key")).to_have_accessible_description(
        "核对所选渠道的 Key、分组、报价和目录。"
    )
    catalog.locator(".catalog-differences > summary").click()
    expect(catalog.get_by_text("目录差异清单缺少证据，待核实。", exact=True)).to_be_visible()
    expect(catalog.get_by_text("网页和 Key 目录一致。", exact=True)).to_have_count(0)
    region.get_by_role("button", name=re.compile(r"^暂不可使用\s+2$")).click()
    row = region.locator("[data-model='lab/degraded']")
    expect(row.locator("[data-testid='model-group-reason']")).to_have_text("线路诊断证据待核实")
    assert_no_page_overflow(page)
    assert all(method == "GET" for method, _ in requests), requests
    return len(requests)


def exercise_probe_review(page, requests):
    page.goto(ORIGIN + MODEL_PAGE)
    region = page.get_by_role("region", name="北辰模型目录")
    summary = region.locator(".model-diagnostics > summary")
    expect(summary).to_have_accessible_name("诊断信息 1 个渠道需要处理")
    summary.focus()
    page.keyboard.press("Enter")
    channel = region.get_by_role("region", name="Gemini 渠道诊断")
    expect(channel.get_by_text("影响 6 个型号", exact=True)).to_be_visible()
    manual = channel.locator("div.diagnostic-group")
    expect(manual.get_by_role("heading", name="需要你处理")).to_be_visible()
    expect(manual.get_by_text("0/6 个模型至少有一个协议通过")).to_be_visible()
    for index in range(5):
        failure = f"lab/unpublished-{index} · OpenAI Responses · 上游未提供该端点（HTTP 404） · endpoint_unsupported"
        expect(manual.get_by_text(failure, exact=True)).to_be_visible()
    rate_limited = "lab/rate-limited · OpenAI Responses · 上游暂时限流（HTTP 429） · rate_limited"
    expect(manual.get_by_text(rate_limited, exact=True)).to_have_count(0)
    automatic = channel.locator("details.diagnostic-group")
    pending = automatic.locator("summary")
    expect(pending).to_have_text("后台自动处理中（1）")
    pending.focus()
    page.keyboard.press("Space")
    expect(automatic.get_by_text(rate_limited, exact=True)).to_be_visible()
    for index in range(5):
        observation = manual.get_by_text(f"lab/unpublished-{index} · OpenAI Responses", exact=False).locator("..")
        observed_at = observation.locator("time")
        expect(observed_at).to_have_attribute("datetime", probe_failure_time(index))
        expect(observed_at).to_contain_text(f"12/04 10:0{index}（北京时间）")
    assert ("GET", f"{BEICHEN}/probes") in requests, requests
    assert all(method == "GET" for method, _ in requests), requests
    assert_no_page_overflow(page)
    return len(requests)


def exercise_student_grace(page, requests):
    page.goto(ORIGIN + "/student/models")
    row = page.locator("[data-model='lab/manual']")
    expect(row.get_by_text("宽限样例", exact=True)).to_be_visible()
    expect(row.get_by_text("探活短时异常", exact=False)).to_have_count(0)
    row.get_by_role("button", name="申请模型 宽限样例").click()
    dialog = page.get_by_role("dialog")
    selects = dialog.get_by_role("combobox")
    expect(selects).to_have_count(2)
    selects.nth(0).select_option("project-1")
    selects.nth(1).select_option("mentor-1")
    dialog.get_by_role("button", name="提交模型申请").click()
    expect(dialog.get_by_text("已提交给 测试导师 审核。", exact=True)).to_be_visible()
    assert requests.count(("POST", "/api/v1/student/model-applications")) == 1, requests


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
        scoped = [(width, height, motion, "provider") for width, height in [(375, 812), (1280, 900)]
                  for motion in ("reduce", "no-preference")]
        default = [(width, 900, "reduce", "default") for width in (320, 360, 375, 1280)]
        for width, height, motion, entry in scoped + default + [(375, 900, "reduce", "probe"), (375, 900, "reduce", "student")]:
            context = browser.new_context(viewport={"width": width, "height": height}, locale="zh-CN",
                                          timezone_id="Asia/Shanghai", service_workers="block", reduced_motion=motion)
            try:
                requests, unexpected, errors = [], [], []
                state = {"deny_overview": False}
                if entry == "student":
                    state["student"] = True
                if entry != "provider":
                    channels = ("CC1", "G3", "Gemini", "GM1") if entry == "default" else ("Gemini",)
                    state["website_keys"] = {"status": "current", "last_seen": TIME, "keys": [
                        {"id": index + 1, "name": channel, "group_name": channel, "group_id": 7, "rate": "1",
                         "status": "active", "enabled": True, "credential_id": channel, "match_status": "matched"}
                        for index, channel in enumerate(channels)
                    ]}
                if entry == "default":
                    state["overview"] = review_overview
                if entry == "probe":
                    state["overview"] = review_probe_overview
                    state["probes"] = {"run": PROBE_RUN, "results": [
                        {"provider_id": "north", "credential_id": "Gemini", "model": f"lab/unpublished-{index}",
                         "protocol": "openai_responses", "status_code": 404, "error_code": "endpoint_unsupported",
                         "duration_ms": 22, "checked_at": probe_failure_time(index), "detail": {"max_output_tokens": 1}}
                        for index in range(5)
                    ]}
                mock_requests(context, dist, requests, unexpected, state)
                page = context.new_page()
                page.set_default_timeout(5_000)
                page.on("pageerror", lambda error: errors.append(str(error)))
                if entry == "default":
                    count = exercise_default_summary(page, requests, args.screenshots, width)
                elif entry == "probe":
                    count = exercise_probe_review(page, requests)
                elif entry == "student":
                    exercise_student_grace(page, requests)
                    count = sum(method == "GET" for method, _ in requests)
                else:
                    count = exercise(page, requests, state, args.screenshots if motion == "reduce" else None, width)
                assert not errors, errors
                assert not unexpected, unexpected
                report = {"entry": entry, "width": width, "height": height,
                          "motion": motion, "read_requests": count, "writes": sum(method != "GET" for method, path in requests
                              if path.startswith("/api/v1/teacher/")), "status": "passed"}
                assert report["writes"] == 0, requests
                print(json.dumps(report), flush=True)
            finally:
                context.close()
        print(f"Chrome {browser.version}", flush=True)
        browser.close()


if __name__ == "__main__":
    main()
