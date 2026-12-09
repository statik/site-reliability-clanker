"""The shared vectors of internal/scrub: the mirror gives the output that Go gives.

internal/scrub/vectors_test.go runs the same file against the Go scrubber, so a case that
passes here and there shows that the two scrubbers agree.
"""

import json
from typing import Any

import pytest

from clanker_evals.gotext import cut, replace_values, scrub, scrub_json
from clanker_evals.repo import ROOT

VECTORS: dict[str, Any] = json.loads(
    (ROOT / "internal" / "scrub" / "testdata" / "vectors.json").read_text(encoding="utf-8")
)


def cases(section: str) -> list[Any]:
    return [pytest.param(case, id=case["name"]) for case in VECTORS[section]]


@pytest.mark.parametrize("case", cases("text"))
def test_scrub_gives_the_output_of_go(case: dict[str, Any]) -> None:
    got = scrub(case["in"], case.get("known", []))
    assert got == case["want"]
    assert not case.get("secret") or case["secret"] not in got


@pytest.mark.parametrize("case", cases("values"))
def test_replace_values_gives_the_output_of_go(case: dict[str, Any]) -> None:
    assert replace_values(case["in"], case["values"], "X") == case["want"]


@pytest.mark.parametrize("case", cases("json"))
def test_scrub_json_gives_the_output_of_go(case: dict[str, Any]) -> None:
    assert scrub_json(case["in"], case.get("known", [])) == case["want"]


@pytest.mark.parametrize("case", cases("cut"))
def test_cut_gives_the_output_of_go(case: dict[str, Any]) -> None:
    assert cut(case["in"], case["limit"], case.get("known", [])) == case["want"]


@pytest.mark.parametrize("case", cases("text"))
def test_a_second_pass_of_scrub_changes_nothing(case: dict[str, Any]) -> None:
    assert scrub(case["want"], case.get("known", [])) == case["want"]


@pytest.mark.parametrize(
    "text", ["", "{", '{"a":}', "{} {}", '"a" "b"', '{"a":"b"', "]", "NaN", '{"a":Infinity}']
)
def test_scrub_json_refuses_a_text_that_is_not_one_json_value(text: str) -> None:
    with pytest.raises(ValueError):
        scrub_json(text)


def test_every_section_has_cases() -> None:
    assert all(VECTORS[section] for section in ("text", "values", "json", "cut"))
