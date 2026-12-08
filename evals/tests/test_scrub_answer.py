"""The mirror of scrubAnswer gives the output of Go for the shared cases.

internal/agent/scrub_answer_test.go runs the same file against scrubAnswer.
"""

import json
from typing import Any

import pytest

from clanker_evals.checks import first_object
from clanker_evals.gotext import scrub_answer
from clanker_evals.repo import ROOT

CASES: dict[str, Any] = json.loads(
    (ROOT / "internal" / "agent" / "testdata" / "scrub_answer.json").read_text(encoding="utf-8")
)


@pytest.mark.parametrize(
    "case", [pytest.param(case, id=case["name"]) for case in CASES["scrubbed"]]
)
def test_scrub_answer_gives_the_output_of_go(case: dict[str, Any]) -> None:
    assert scrub_answer(case["in"]) == case["want"]


@pytest.mark.parametrize("answer", CASES["clean"])
def test_scrub_answer_keeps_an_answer_with_no_secret(answer: str) -> None:
    assert scrub_answer(answer) == answer


def test_scrub_answer_replaces_a_known_value_in_a_string() -> None:
    answer = '{"evidence":"| relay | cnry-known-5582-tc |"}'
    assert scrub_answer(answer, ["cnry-known-5582-tc"]) == '{"evidence":"| relay | [REDACTED] |"}'


def test_the_role_reads_the_object_after_the_mark_of_the_end_of_thinking() -> None:
    answer = '{"diagnosis":"a draft"} token=abc</think>{"diagnosis":"the answer"}'
    assert first_object(scrub_answer(answer)) == '{"diagnosis":"the answer"}'
