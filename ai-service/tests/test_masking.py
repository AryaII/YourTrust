"""Masking before sending (CI-O-011 (2), architecture §10 privacy row): the rules, the one wrapper every app call
passes through, and the verifier's grounding check on a page that holds a phone number (like with like)."""

from __future__ import annotations

import asyncio
import json

import pytest

from yt_ai.config import Settings
from yt_ai.engine import TaskContext
from yt_ai.main import create_app
from yt_ai.pages import Page
from yt_ai.providers import FakeProvider, MaskingProvider, fake_verify, from_settings
from yt_ai.providers.base import CompletionRequest
from yt_ai.providers.masking import ID_MASK, PHONE_MASK, id_checksum_ok, mask_data, mask_text
from yt_ai.publisher import MemoryPublisher
from yt_ai.tasks.common import cap_texts
from yt_ai.tasks.verify import Item, ground, norm_text, norm_url, published_body, repeat_key

from .engine_kit import FakeSleep
from .test_verify import Kit, hits, task

# A syntactically valid identity number (area 110101, born 1990-03-07, checksum right); not a real person's.
ID = "11010119900307109X"


def test_id_fixture_checksum() -> None:
    assert id_checksum_ok(ID) and not id_checksum_ok(ID[:-1] + "1")


@pytest.mark.parametrize(
    ("text", "want"),
    [
        ("电话13812345678联系", f"电话{PHONE_MASK}联系"),
        ("call 19912345678.", f"call {PHONE_MASK}."),
        ("+86 138 1234 5678", PHONE_MASK),
        ("+86-138-1234-5678，谢谢", f"{PHONE_MASK}，谢谢"),
        ("8613812345678", PHONE_MASK),
        ("（15012345678）", f"（{PHONE_MASK}）"),
        (f"身份证{ID}已登记", f"身份证{ID_MASK}已登记"),
        (f"id {ID.lower()} ok", f"id {ID_MASK} ok"),
        (f"两个：13812345678、{ID}", f"两个：{PHONE_MASK}、{ID_MASK}"),
    ],
)
def test_masked(text: str, want: str) -> None:
    assert mask_text(text) == want


@pytest.mark.parametrize(
    "text",
    [
        "金额 13812345678.50 元",  # an amount with decimals (review finding 6: a mobile prefix on purpose)
        "金额 12345678901.50 元",
        "0.13812345678",  # a decimal fraction
        "日期 2026-12-30 20261230",  # dates
        "订单号 202612301381234567890",  # a longer digit run
        "订单号A13812345678",  # glued to a letter
        "单号13812345678X9",  # glued to letters/digits on the right
        "12812345678",  # 12x is not a mobile prefix
        "1381234567",  # 10 digits
        "https://example.com/item/13812345678?ref=15012345678",  # inside a URL
        "见 www.example.com/u/13812345678 页面",
        "110101199003071091",  # 18 digits with a wrong check character
        "110101199013076638",  # month 13
        "01HZXK3M9V13812345678ABCDE",  # a ULID-like id
        "版本 v1.3.8 共 3812345678 次",
    ],
)
def test_not_masked(text: str) -> None:
    assert mask_text(text) == text


def test_eleven_digit_amount_is_masked() -> None:
    """A bare 11-digit integer that starts 13-19 cannot be told from a mobile number: masked (the safe side)."""
    assert mask_text("共 13812345678 元") == f"共 {PHONE_MASK} 元"


def test_number_after_a_url_followed_by_chinese_is_masked() -> None:
    """Review finding 1: a URL ends at the first non-ASCII character."""
    assert mask_text("见https://a.cn/p电话13812345678") == f"见https://a.cn/p电话{PHONE_MASK}"
    assert mask_text("见 www.a.cn/p，热线13812345678") == f"见 www.a.cn/p，热线{PHONE_MASK}"


def test_cap_texts_masks_before_cutting() -> None:
    """Review finding 2: a cut inside a number never leaves its unmasked head."""
    capped, cut = cap_texts(["电话13812345678", f"证件{ID}"], item_max=8, total_max=100)
    assert capped == [f"电话{PHONE_MASK}", f"证件{ID_MASK}"] and not cut
    capped, _ = cap_texts(["电话13812345678"], item_max=4, total_max=100)
    assert capped == ["电话[手"] and not any(c.isdigit() for c in capped[0])


def test_published_body_and_repeat_key_are_masked() -> None:
    """Review finding 3: a number copied into the body is not published; an older unmasked body still repeats."""
    item = Item("support", "热线13812345678可咨询检测结果。", URL_P, "市民可拨打热线" + PHONE_MASK + "咨询检测结果")
    assert "13812345678" not in published_body(item)
    old = repeat_key("support", "热线13812345678可咨询检测结果。", URL_P)
    assert old == repeat_key("support", f"热线{PHONE_MASK}可咨询检测结果。", URL_P)


def test_app_masks_an_injected_provider_too() -> None:
    """Review finding 4: the object the app, the engine and the judge get is a MaskingProvider."""
    fake = FakeProvider()
    app = create_app(Settings(consumer_enabled=False), provider=fake, publisher=MemoryPublisher())
    assert isinstance(app.state.provider, MaskingProvider) and app.state.provider.inner is fake
    assert MaskingProvider.around(app.state.provider) is app.state.provider


def test_url_kept_while_text_around_it_is_masked() -> None:
    s = "来源 https://a.example/p/13812345678 电话 13912345678"
    assert mask_text(s) == f"来源 https://a.example/p/13812345678 电话 {PHONE_MASK}"


def test_idempotent_and_no_digit_left() -> None:
    s = f"电话 138-1234-5678 和 {ID}"
    once = mask_text(s)
    assert mask_text(once) == once
    assert not any(c.isdigit() for c in once.replace("电话", ""))


def test_mask_data_masks_string_values_only() -> None:
    data = {"13812345678": "13812345678", "n": 13812345678, "list": ["13812345678", {"x": ID}], "t": ("15012345678",)}
    assert mask_data(data) == {
        "13812345678": PHONE_MASK,
        "n": 13812345678,
        "list": [PHONE_MASK, {"x": ID_MASK}],
        "t": [PHONE_MASK],
    }


def test_masking_provider_masks_data_not_instructions() -> None:
    fake = FakeProvider()
    req = CompletionRequest(task="t", instructions="keep 13812345678 here (JSON)", data={"a": "13812345678"})
    asyncio.run(MaskingProvider(fake).complete(req))
    (sent,) = fake.calls
    assert sent.data == {"a": PHONE_MASK} and sent.instructions == req.instructions
    assert req.data == {"a": "13812345678"}  # the caller's request is not changed


@pytest.mark.parametrize("provider", ["fake", "qwen", "anthropic"])
def test_every_app_provider_is_masked(provider: str) -> None:
    p = from_settings(Settings(provider=provider, deploy_env="dev"))
    assert isinstance(p, MaskingProvider)


# ── the verifier: like with like ────────────────────────────────────────────────────────────────────────────────────
URL_P = "https://news.example/water-hotline"
TEXT_P = (
    "某市水务局通报：网传某市自来水含有致癌物的说法不实，市民可拨打热线13812345678咨询检测结果。"
    "水务局表示将每季度公开一次检测结果，接受市民监督，并欢迎媒体到水厂参观采样和检测的全过程。"
    "本次检测由第三方机构完成，覆盖全市各个水厂和主要管网监测点，检测项目包括余氯、浊度、微生物和重金属等指标。"
    "检测报告全文已在水务局官网公开，市民可以随时查询，也可以到各区供水营业厅索取纸质版本。"
    "水务局同时提醒，二次供水设施由物业负责定期清洗消毒，相关记录可以向物业索取，发现水质异常请及时反映。"
)


def test_grounding_masks_page_and_quote_alike() -> None:
    shown = {norm_url(URL_P): TEXT_P}
    masked_quote = "网传某市自来水含有致癌物的说法不实，市民可拨打热线" + PHONE_MASK + "咨询检测结果"
    body = "水务局通报网传某市自来水含有致癌物的说法不实，市民可拨打热线" + PHONE_MASK + "咨询检测结果。"
    # Without masking the page, the quote the model could only write (it saw the masked page) is not found:
    assert norm_text(TEXT_P).find(norm_text(masked_quote)) == -1
    assert ground(Item("refute", body, URL_P, masked_quote), shown) is None
    # A quote with the number as written (a model that saw it unmasked) is found too, and its body's number holds.
    raw_quote = masked_quote.replace(PHONE_MASK, "13812345678")
    assert ground(Item("refute", body.replace(PHONE_MASK, "13812345678"), URL_P, raw_quote), shown) is None
    # A number the page does not have is still not grounded.
    assert ground(Item("refute", body + "共有7个监测点。", URL_P, masked_quote), shown) == "not_grounded"


@pytest.mark.usefixtures("engine")  # once per loop engine (tests/engines.py)
def test_verify_run_with_a_phone_on_the_page_keeps_the_item_and_never_sends_the_number() -> None:
    fake = FakeProvider(canned={"verify": fake_verify})
    kit = Kit(provider=fake, search_hits=hits(URL_P), page_map={URL_P: Page(URL_P, URL_P, "通报", TEXT_P)})
    t = task()
    ctx = TaskContext(t, kit.settings, MaskingProvider(fake), kit.content, kit.budget, kit.clock, FakeSleep(), 2.0)
    res = asyncio.run(kit.handler(t, ctx))
    p = res.payload
    assert p["status"] == "ok", p["process"]
    [ev] = p["evidence"]
    assert ev["source_url"] == URL_P and PHONE_MASK in ev["body"] and "13812345678" not in ev["body"]
    assert p["process"]["sources_dropped"] == []
    sent = json.dumps([r.data for r in fake.calls], ensure_ascii=False)
    assert "13812345678" not in sent and PHONE_MASK in sent
