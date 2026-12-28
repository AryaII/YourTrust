"""The search corpus of the dev/ci stack (`YT_AI_SEARCH_PRIMARY=fake`, `YT_ENV` dev or ci): one fixed page that every
search finds, so the AI-bounty chain (FR-BT-11) runs end to end with the fake model and no network. The page says
what it is; nothing here is about any real claim. Outside dev and ci the fake search finds nothing.
"""

from __future__ import annotations

from .pages import FakePageReader, Page
from .search import FakeSearchProvider, SearchHit

DEV_PAGE_URL = "https://verify.example/yourtrust-dev-page"
DEV_PAGE_TITLE = "YourTrust 开发环境测试网页"
DEV_PAGE_TEXT = (
    "这是 YourTrust 开发环境的测试网页，只在本地和持续集成中出现，不是真实的资料来源。\n"
    "开发环境的测试模型会读取这一页，并从中摘录一句作为证据，用来检查 AI 核实悬赏从发布、核实、初审到验收的整条流程。\n"
    "本页不支持也不反对任何说法；看到这条证据时，请把它当作流程演示，而不是事实依据。\n"
    "如果你在正式环境里看到这一页，说明搜索配置有误，请联系平台维护者。\n"
    "开发环境的说明到此为止，本页没有其他内容，也不会随时间改变。"
)


def dev_search() -> FakeSearchProvider:
    hit = SearchHit(title=DEV_PAGE_TITLE, url=DEV_PAGE_URL, snippet="YourTrust 开发环境测试网页（不是真实来源）")
    return FakeSearchProvider(default=(hit,))


def dev_pages() -> FakePageReader:
    return FakePageReader({DEV_PAGE_URL: Page(DEV_PAGE_URL, DEV_PAGE_URL, DEV_PAGE_TITLE, DEV_PAGE_TEXT)})
