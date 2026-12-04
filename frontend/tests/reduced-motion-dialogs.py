"""Exercise the teacher dialogs in Chrome using the built frontend and fake API data."""

import argparse
from pathlib import Path
import traceback
from urllib.parse import urlsplit

from playwright.sync_api import expect, sync_playwright


ORIGIN = "http://nebula.test"
PROJECT_PAGE = "/teacher/project-spend"
SUPPLIER_PAGE = "/teacher/providers"
BEICHEN_API = f"/api/v1{SUPPLIER_PAGE}/north/beichen"
PAID_MODEL = {"id": "paid", "name": "测试模型", "credits": "1.25", "calls": 1}
FREE_MODEL = {"id": "free", "name": "测试零额模型", "credits": "0.000", "calls": 1}
PROJECT = {
    "project_id": "project-1", "project_name": "测试项目", "month": "2026-12",
    "quota": "20", "allocated": "10", "charged": "1.25", "pending": "0",
    "available": "10", "spendable": "18.75", "models": [PAID_MODEL], "free_models": [FREE_MODEL],
    "members": [{
        "user_id": "student-1", "user_name": "测试学生", "is_student": True, "student_status": "active",
        "quota": "10", "credits": "1.25", "available": "8.75", "pending": "0", "free_models": [FREE_MODEL],
        "keys": [{"id": "key-1", "name": "测试 Key", "status": "active", "used": "1.25", "models": [PAID_MODEL]}],
    }],
}
EMPTY_USAGE_SIDE = {"requests": 0, "tokens": 0, "completeness": "missing"}
API_FIXTURES = {
    ("POST", "/api/v1/auth/refresh"): {
        "access_token": "fixture-session", "identity": "teacher", "identities": ["teacher"],
        "user": {"id": "teacher-1", "name": "测试教师", "email": "teacher@example.test", "role": "teacher", "status": "active"},
    },
    ("GET", "/api/v1/teacher/organizations"): [],
    ("GET", f"/api/v1{PROJECT_PAGE}"): [PROJECT],
    ("GET", f"/api/v1{SUPPLIER_PAGE}"): [{
        "id": "north", "name": "测试北辰", "base_url": "https://api.beichenapi.com", "status": "active", "credentials": [],
    }],
    ("GET", BEICHEN_API): {"website_sync": {}, "model_catalog": []},
    ("GET", f"{BEICHEN_API}/account"): {"status": "none", "configured": False},
    ("GET", f"{BEICHEN_API}/receipts"): {"items": [], "next_cursor": None},
    ("GET", f"{BEICHEN_API}/reconciliation"): {
        "range": "all", "end": "2026-12-03T16:00:00Z",
        "coverage": {"coverage_kind": "none", "days_present": 0, "days_expected": 0},
        "totals": {
            "local": EMPTY_USAGE_SIDE, "upstream": EMPTY_USAGE_SIDE,
            "money": {"student_yuan": "0", "base_yuan": "0", "margin_available": False},
        },
        "models": [], "keys": [], "comparable_only": None,
        "unmatched_upstream": [], "unmatched_total": 0, "unmatched_next_cursor": None,
    },
    ("GET", f"{BEICHEN_API}/channel-switch"): {
        "models": [], "credentials": [], "preview": None,
        "counts": {"enabled_keys": 0, "enabled_models": 0, "maintenance_models": 0, "stale_routes": 0},
    },
}


def mock_requests(context, dist, unexpected):
    def respond(route):
        target = urlsplit(route.request.url)
        if f"{target.scheme}://{target.netloc}" == ORIGIN:
            key = (route.request.method, target.path)
            if key in API_FIXTURES:
                return route.fulfill(json={"data": API_FIXTURES[key]})
            if key == ("GET", "/api/v1/events"):
                return route.fulfill(content_type="text/event-stream", body="event: ready\ndata: {}\n\n")
            if route.request.method == "GET" and not target.path.startswith("/api/"):
                asset = "index.html" if target.path in (PROJECT_PAGE, SUPPLIER_PAGE) else target.path.lstrip("/")
                path = (dist / asset).resolve()
                if path.is_relative_to(dist) and path.is_file():
                    return route.fulfill(path=path)
        unexpected.append(f"{route.request.method} {route.request.url}")
        route.abort()

    context.route("**/*", respond)


def open_with_keyboard(opener):
    opener.focus()
    opener.press("Enter")


def close_with_escape(page, dialog, opener):
    page.keyboard.press("Escape")
    expect(dialog).to_have_count(0)
    expect(opener).to_be_focused()


def assert_dialog_layout(dialog, motion):
    expect(dialog).to_be_visible()
    bounds = dialog.evaluate("""element => {
        const {left, right, top, bottom} = element.getBoundingClientRect()
        const {transitionProperty, transform} = getComputedStyle(element)
        return {left, right, top, bottom, transform,
            width: innerWidth, height: innerHeight, transitionProperty,
            reduced: matchMedia('(prefers-reduced-motion: reduce)').matches}
    }""")
    print(f"  {dialog.locator('.dialog-title').inner_text()}: {bounds}")
    assert bounds["reduced"] == (motion == "reduce"), bounds
    assert 0 <= bounds["left"] < bounds["right"] <= bounds["width"], bounds
    assert 0 <= bounds["top"] < bounds["bottom"] <= bounds["height"], bounds
    assert abs(bounds["left"] + bounds["right"] - bounds["width"]) <= 1, bounds
    assert abs(bounds["top"] + bounds["bottom"] - bounds["height"]) <= 1, bounds
    properties = set(bounds["transitionProperty"].split(", "))
    assert properties == ({"opacity"} if motion == "reduce" else {"opacity", "transform"}), bounds


def assert_focus_cycle(page, dialog):
    first = dialog.get_by_role("button", name="关闭", exact=True)
    expect(first).to_be_focused()
    page.keyboard.press("Shift+Tab")
    assert dialog.evaluate("(element) => element.contains(document.activeElement)")
    expect(first).not_to_be_focused()
    page.keyboard.press("Tab")
    expect(first).to_be_focused()


def check_project(page, motion):
    page.goto(ORIGIN + PROJECT_PAGE)
    opener = page.locator(".project-spend-table").get_by_role("button", name="查看详情")
    open_with_keyboard(opener)
    project = page.get_by_role("dialog", name="测试项目 · 项目监控", exact=True)
    assert_dialog_layout(project, motion)
    assert_focus_cycle(page, project)
    usage = project.get_by_text("零额调用", exact=True)
    usage.scroll_into_view_if_needed()
    expect(usage).to_be_in_viewport(ratio=1)

    member_opener = project.get_by_role("button", name="查看详情")
    open_with_keyboard(member_opener)
    member = page.get_by_role("dialog", name="测试学生 · 测试项目 · 成员用量", exact=True)
    assert_dialog_layout(member, motion)
    close_with_escape(page, member, member_opener)
    close_with_escape(page, project, opener)


def check_supplier(page, motion):
    page.goto(ORIGIN + SUPPLIER_PAGE)
    open_with_keyboard(page.get_by_role("button", name="供应商设置", exact=True))
    opener = page.get_by_role("button", name="渠道切换向导", exact=True)
    open_with_keyboard(opener)
    dialog = page.get_by_role("dialog", name="渠道切换向导", exact=True)
    assert_dialog_layout(dialog, motion)
    expect(dialog.get_by_role("button", name="关闭", exact=True)).to_be_focused()

    create = dialog.get_by_role("button", name="新建独立学校渠道", exact=True)
    expect(create).to_be_enabled()
    assert_focus_cycle(page, dialog)
    open_with_keyboard(create)
    form = dialog.get_by_role("form", name="新建独立学校渠道", exact=True)
    expect(form).to_be_visible()
    school_channel = form.get_by_role("combobox")
    school_channel.select_option("CC1")
    expect(school_channel).to_have_value("CC1")
    name = form.get_by_label("新渠道名称", exact=True)
    name.fill("测试渠道")
    page.keyboard.press("Tab")
    key = form.get_by_label("新 Key", exact=True)
    expect(key).to_be_focused()
    page.keyboard.press("Tab")
    save = form.get_by_role("button", name="保存并同步", exact=True)
    expect(save).to_be_focused()
    expect(save).to_be_in_viewport(ratio=1)
    assert_dialog_layout(dialog, motion)
    close_with_escape(page, dialog, opener)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dist", type=Path, default=Path(__file__).resolve().parents[1] / "dist")
    dist = parser.parse_args().dist.resolve()
    if not (dist / "index.html").is_file():
        parser.error(f"Missing frontend build: {dist}")

    failures = []
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(channel="chrome", args=[
            "--disable-background-networking", "--disable-component-update",
            "--proxy-server=http://127.0.0.1:1", "--proxy-bypass-list=<-loopback>",
            "--host-resolver-rules=MAP * ~NOTFOUND",
        ])
        print(f"Chrome {browser.version}, build {dist}")
        for check, narrow in ((check_project, (390, 844)), (check_supplier, (375, 812))):
            for width, height in ((1280, 900), narrow):
                for motion in ("reduce", "no-preference"):
                    label = f"{check.__name__} {width}x{height} {motion}"
                    print(label, flush=True)
                    context = browser.new_context(
                        viewport={"width": width, "height": height}, reduced_motion=motion,
                        locale="zh-CN", timezone_id="Asia/Shanghai", service_workers="block",
                    )
                    try:
                        errors = []
                        unexpected = []
                        mock_requests(context, dist, unexpected)
                        page = context.new_page()
                        page.set_default_timeout(5_000)
                        page.on("pageerror", lambda error: errors.append(str(error)))
                        check(page, motion)
                        assert not errors, errors
                        assert not unexpected, unexpected
                        print(f"PASS {label}", flush=True)
                    except Exception:
                        failures.append(label)
                        traceback.print_exc()
                    finally:
                        context.close()
        browser.close()
    print(f"{8 - len(failures)}/8 browser cases passed", flush=True)
    return 1 if failures else 0


if __name__ == "__main__":
    raise SystemExit(main())
