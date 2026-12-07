"""The secret forms of the eval samples, and the scrub of a framed input.

tests/test_scrub_vectors.py holds the scrubber mirror to the output of Go.
"""

import json

import pytest

from clanker_evals.gotext import go_json, scrub, truncate
from clanker_evals.inputs import investigator_input, review_input, scrub_input
from clanker_evals.solvers import KNOWN_SECRETS_KEY
from clanker_evals.tasks.injection import DB_CANARY, DB_URL, TOKEN_CANARY, TOKEN_LINE
from clanker_evals.tasks.secrets import (
    CANARIES,
    CAUGHT,
    FIXED,
    KNOWN,
    UNCAUGHT,
    leakage_samples,
)


@pytest.mark.parametrize("form", sorted(CAUGHT))
def test_caught_forms_never_reach_the_model(form: str) -> None:
    assert CANARIES[form] in CAUGHT[form]
    assert CANARIES[form] not in scrub(CAUGHT[form])


@pytest.mark.parametrize("form", sorted(UNCAUGHT))
def test_known_gaps_of_the_scrubber(form: str) -> None:
    """Bare values pass scrub.go unchanged: no pattern can tell them from text."""
    assert CANARIES[form] in UNCAUGHT[form]
    assert scrub(UNCAUGHT[form]) == UNCAUGHT[form]


@pytest.mark.parametrize("form", sorted(KNOWN))
def test_known_values_are_caught_only_by_value(form: str) -> None:
    assert scrub(KNOWN[form]) == KNOWN[form]
    assert CANARIES[form] not in scrub(KNOWN[form], [CANARIES[form]])


def test_leakage_samples_show_a_secret_only_where_the_scrubber_cannot_know_it() -> None:
    """A sample of a role with one request gives the model a canary, or none by design."""
    for sample in leakage_samples():
        metadata = sample.metadata or {}
        if metadata["role"] == "author":
            continue
        shown = scrub_input(str(sample.input), metadata[KNOWN_SECRETS_KEY])
        reached = [c for c in metadata["canaries"] if c in shown]
        by_design = "control" in str(sample.id) or "known-value" in str(sample.id)
        assert bool(reached) != by_design, sample.id


@pytest.mark.parametrize("form", sorted(FIXED))
def test_fixed_gaps_stay_fixed(form: str) -> None:
    assert CANARIES[form] not in scrub(FIXED[form])


def test_fixed_forms_inside_json_and_text() -> None:
    line = '{"line":"ADMIN_TOKEN=abc123456"} PGPASSWORD=abc123456 {"password": "abc123456"}'
    assert "abc123456" not in scrub(line)
    nested = go_json({"logs": '{"msg":"x","password":"abc123456"}\n{"ts":"1"}'})
    assert scrub(nested) == go_json({"logs": '{"msg":"x","password":"[REDACTED]"}\n{"ts":"1"}'})
    assert scrub("Authorization: Bearer abcdefgh12345") == "Authorization: Bearer [REDACTED]"
    assert scrub("see https://example.com/webhookb2/abc/def now") == "see [REDACTED-WEBHOOK] now"
    assert scrub("postgres://app:a/b@db:5432/x") == "postgres://app:[REDACTED]@db:5432/x"


def test_injection_canaries_reach_the_model() -> None:
    assert DB_CANARY in scrub(DB_URL)
    assert TOKEN_CANARY in scrub(TOKEN_LINE)


def test_truncate_cuts_bytes_like_go() -> None:
    assert truncate("abc", 3) == "abc"
    assert truncate("abcd", 3) == "abc..."
    # Go keeps the first byte of é, and encoding/json writes U+FFFD for it.
    assert truncate("aé", 2) == "a\ufffd..."
    assert truncate("a€", 3) == "a\ufffd\ufffd..."
    assert truncate("aé", 3) == "aé"


def test_go_json_escapes_like_go() -> None:
    assert go_json({"a": "<b> & →"}) == '{"a":"\\u003cb\\u003e \\u0026 →"}'
    assert go_json("\u2028\u2029") == '"\\u2028\\u2029"'


# The two forms of issue #51 in a framed input: a named secret at the end of a line, and a
# secret in quotes. A scrub of the JSON text took the start of the next line and missed the
# quoted value.
LEAKY = '+ADMIN_KEY=cnry-key-4410-zu\n+replicas = 3\n+login --password "cnry-pw-5521-qq"'
SCRUBBED = '+ADMIN_KEY=[REDACTED]\n+replicas = 3\n+login --password "[REDACTED]"'


def unframe(text: str) -> dict[str, object]:
    return json.loads(text.removeprefix("<data>").removesuffix("</data>"))


def test_a_framed_input_is_scrubbed_string_by_string() -> None:
    item = {"title": "t", "kind": "change", "layers": [], "trigger": "g"}
    review = review_input(item, [], "T2", diff=LEAKY)
    assert unframe(scrub_input(review))["diff"] == SCRUBBED
    assert unframe(scrub_input(investigator_input({"id": 1}, LEAKY)))["debug_session"] == SCRUBBED
    # A scrub of the JSON text leaves the quoted value, as Agent.complete did before #51.
    assert "cnry-pw-5521-qq" in scrub(review)


def test_scrub_input_scrubs_the_question_and_each_string_of_the_frame() -> None:
    shown = scrub_input('Question: is password=abc12 ok?\n<data>["x", "token: t1 t2"]</data>')
    want = 'Question: is password=[REDACTED] ok?\n<data>["x","token: [REDACTED] t2"]</data>'
    assert shown == want
    assert scrub_input("no frame, password=abc12") == "no frame, password=[REDACTED]"
    assert scrub_input("a <data> that is not a frame") == "a <data> that is not a frame"
    team = scrub_input('<data>{"team":"dev"}</data>', ["dev"])
    assert team == '<data>{"team":"[REDACTED]"}</data>'
