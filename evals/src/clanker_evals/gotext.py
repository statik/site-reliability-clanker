"""Text helpers that behave like the Go runtime: JSON encoding, cuts and scrubbing."""

import json
import re
from collections.abc import Iterable
from typing import Any

# The rules of internal/scrub/scrub.go: the Go pattern and the Go replacement, unchanged.
# tests/test_mirrors.py fails when this list and the Go file differ.
GO_SCRUB_RULES: list[tuple[str, str]] = [
    (r"(?i)([a-z][a-z0-9+.-]*://[^:/\s@]*):[^@\s]+@", "$1:[REDACTED]@"),
    (r"eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}", "[REDACTED-TOKEN]"),
    (r"\b(AKIA|ASIA)[A-Z0-9]{16}\b", "[REDACTED-AWS-KEY]"),
    (r"\bsk-[A-Za-z0-9_-]{16,}\b", "[REDACTED-API-KEY]"),
    (r"\b(ghp|gho|ghu|ghs|ghr|github_pat)_[A-Za-z0-9_]{20,}", "[REDACTED-TOKEN]"),
    (r"\b(?:xox[abpre]|xapp)-[A-Za-z0-9-]{10,}", "[REDACTED-SLACK-TOKEN]"),
    (r"(?i)((?:bearer|basic)\s+)[A-Za-z0-9._~+/=-]{8,}", "$1[REDACTED]"),
    (r"""(?i)https?://[^\s"']*(webhook|hooks)[^\s"']*""", "[REDACTED-WEBHOOK]"),
    (
        r"""(?i)([a-z0-9_.-]*(?:password|passwd|_pass|pwd|secret|token|api[_-]?key|_key)"""
        r"""[a-z0-9_.-]*(?:\\*")?\s*[=:]\s*(?:\\*")?)(?:\\+[^"\s\\]|[^\s",}\\])+"""
        r"""(?:(?:\\\\)+(["\s]|$)|(?:\\\\\\\\)+(\\"))?""",
        "$1[REDACTED]$2$3",
    ),
    (
        r"""(?i)(--[a-z0-9-]*(?:password|passwd|token|secret|api-?key) +(?:\\*")?)"""
        r"""(?:\\+[^"\s\\]|[^\s",}\\-])(?:\\+[^"\s\\]|[^\s",}\\])*"""
        r"""(?:(?:\\\\)+(["\s]|$)|(?:\\\\\\\\)+(\\"))?""",
        "$1[REDACTED]$2$3",
    ),
    (
        r"""(\bredis-cli\b(?:[^\n|;&\\]|\\+")*?\s(?:-a|--pass)[ =](?:\\*")?)"""
        r"""(?:\\+[^"\s\\]|[^\s",}\\])+(?:(?:\\\\)+(["\s]|$)|(?:\\\\\\\\)+(\\"))?""",
        "$1[REDACTED]$2$3",
    ),
    (
        r"""(\b(?:sshpass|mysql|mysqldump|mysqladmin|mariadb|mongosh|mongodump)\b"""
        r"""(?:[^\n|;&\\]|\\+")*?\s-p ?(?:\\*")?)"""
        r"""(?:\\+[^"\s\\]|[^\s",}\\])+(?:(?:\\\\)+(["\s]|$)|(?:\\\\\\\\)+(\\"))?""",
        "$1[REDACTED]$2$3",
    ),
    (
        r"""(?i)((?:password|passwd|passphrase|credential|secret|token|api[ _-]?key)"""
        r"""s?\s+(?:is|was)\s+(?:now\s+)?(?:\\*")?)(?:\\+[^"\s\\]|[^\s",}\\])*"""
        r"""(?:[a-z](?:\\+[^"\s\\]|[^\s",}\\])*[0-9]|[0-9](?:\\+[^"\s\\]|[^\s",}\\])*[a-z])"""
        r"""(?:\\+[^"\s\\]|[^\s",}\\])*(?:(?:\\\\)+(["\s]|$)|(?:\\\\\\\\)+(\\"))?""",
        "$1[REDACTED]$2$3",
    ),
    (
        r"-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----",
        "[REDACTED-PRIVATE-KEY]",
    ),
]

# MinKnownLength of values.go and knownReplacement of scrub.go.
MIN_KNOWN_LENGTH = 8
KNOWN_REPLACEMENT = "[REDACTED]"

# The characters of \s in RE2. The re module also counts the vertical tab as a space.
_RE2_SPACE = "\\t\\n\\f\\r "
# Under (?i), RE2 folds s to the long s and k to the Kelvin sign. The re module with
# re.ASCII folds only ASCII letters, so go_pattern names the two letters.
_FOLDS = {"s": "\u017f", "k": "\u212a"}
# An escape of JSON or Go whose last character is a letter or a digit.
_ESCAPE = re.compile(r"\\(?:[bfnrt]|u[0-9a-fA-F]{4})")


def _escape(pair: str, in_class: bool) -> str:
    r"""Return the re form of one escape of RE2, such as \s, inside or outside a class."""
    if pair == "\\s":
        return _RE2_SPACE if in_class else f"[{_RE2_SPACE}]"
    if pair == "\\S":
        return "\\S\\v" if in_class else f"[^{_RE2_SPACE}]"
    return pair


def _close_class(items: list[str], fold: bool) -> str:
    """Return a class with the letters that RE2 adds to it under (?i).

    Args:
        items: The characters and escapes of the class, after the translation of _escape.
        fold: Whether the pattern starts with (?i).
    """
    body = "".join(items)
    positive = body.removeprefix("^")
    added = "".join(
        folded
        for letter, folded in _FOLDS.items()
        if fold and re.fullmatch(f"[{positive}]", letter, re.ASCII | re.IGNORECASE)
    )
    # A - at the end of a class is a character. A letter after it would end a range.
    if items[-1] == "-":
        return "[" + body[:-1] + added + "-]"
    return "[" + body + added + "]"


def go_pattern(pattern: str) -> str:
    r"""Return a pattern of the re module that matches what the RE2 pattern of Go matches.

    Use it with re.ASCII, which gives \b and \w the ASCII meaning of RE2. The function
    writes \s and \S as the characters of RE2, and under (?i) it adds the two letters that
    RE2 folds to s and k.
    """
    fold = pattern.startswith("(?i)")
    out: list[str] = []
    body: list[str] | None = None
    at = 0
    while at < len(pattern):
        char = pattern[at]
        target = out if body is None else body
        if char == "\\":
            target.append(_escape(pattern[at : at + 2], body is not None))
            at += 2
            continue
        if body is not None and char == "]" and body not in ([], ["^"]):
            out.append(_close_class(body, fold))
            body = None
        elif body is None and char == "[":
            body = []
        elif body is None and fold and char.lower() in _FOLDS:
            out.append(f"[{char}{_FOLDS[char.lower()]}]")
        else:
            target.append(char)
        at += 1
    return "".join(out)


_GO_GROUP = re.compile(r"\$(\d)")
_SCRUB_RULES = [
    (re.compile(go_pattern(pattern), re.ASCII), _GO_GROUP.sub(r"\\g<\1>", replacement))
    for pattern, replacement in GO_SCRUB_RULES
]


def _letter_or_digit(char: str) -> bool:
    """Report what unicode.IsLetter or unicode.IsDigit report in Go: a letter, or a digit Nd."""
    return char.isalpha() or char.isdecimal()


def _word_char(char: str) -> bool:
    return char == "_" or _letter_or_digit(char)


def _joiner(char: str) -> bool:
    return char in ("-", ".")


def _in_word(char: str) -> bool:
    return _word_char(char) or _joiner(char)


def _escape_ends(text: str, end: int) -> bool:
    r"""Report whether an escape such as \n or \u003c ends at end, as escapeEnds in Go."""
    return any(_ESCAPE.fullmatch(text, max(0, end - size), end) for size in (2, 6))


def _joins_before(text: str, start: int) -> bool:
    """Report whether a word goes on to the left of the token at start, as joinsBefore."""
    if start == 0 or not _in_word(text[start]):
        return False
    before = text[start - 1]
    if _word_char(before):
        return not _escape_ends(text, start)
    return _joiner(before) and start > 1 and _word_char(text[start - 2])


def _joins_after(text: str, end: int) -> bool:
    """Report whether a word goes on to the right of the token that ends at end, as joinsAfter."""
    if end == len(text) or not _in_word(text[end - 1]):
        return False
    after = text[end]
    if _word_char(after):
        return True
    return _joiner(after) and end + 1 < len(text) and _word_char(text[end + 1])


def _forms(value: str) -> list[str]:
    """Return a value and, when it differs, the value as it is inside a JSON string."""
    inner = go_json(value)[1:-1]
    return [value, inner] if inner != value else [value]


def _spans(text: str, form: str, whole: bool) -> list[tuple[int, int]]:
    """Return the place of each occurrence of form; with whole, of each whole token."""
    found: list[tuple[int, int]] = []
    at = text.find(form)
    while at >= 0:
        end = at + len(form)
        if not whole or not (_joins_before(text, at) or _joins_after(text, end)):
            found.append((at, end))
        at = text.find(form, at + 1)
    return found


def replace_values(text: str, values: Iterable[str], replacement: str) -> str:
    """Return text with each value replaced, as scrub.ReplaceValues does in values.go.

    A value of MIN_KNOWN_LENGTH bytes or more goes wherever it is. A shorter value goes only
    as a whole token, and a shorter value with no letter and no digit stays. Each value also
    goes in its JSON form, and two occurrences that overlap become one replacement.
    """
    spans: list[tuple[int, int]] = []
    for value in values:
        whole = len(value.encode("utf-8")) < MIN_KNOWN_LENGTH
        if whole and not any(_letter_or_digit(char) for char in value):
            continue
        for form in _forms(value):
            spans += _spans(text, form, whole)
    parts: list[str] = []
    end = 0
    for start, stop in sorted(spans):
        if start >= end:
            parts += [text[end:start], replacement]
        end = max(end, stop)
    return "".join([*parts, text[end:]])


def scrub(text: str, known: Iterable[str] = ()) -> str:
    """Return text with every known value and secret pattern replaced, as scrub.Text does.

    Args:
        text: The text that leaves the control plane.
        known: The secret values that the control plane registered with scrub.Add.
    """
    text = replace_values(text, known, KNOWN_REPLACEMENT)
    for pattern, replacement in _SCRUB_RULES:
        text = pattern.sub(replacement, text)
    return text


class _Number(str):
    """The text of a JSON number. scrub.JSON keeps the text of a number unchanged."""


class _Members(list[tuple[str, Any]]):
    """The members of a JSON object in their order. A dict would join two equal keys."""


def _no_constant(name: str) -> Any:
    raise ValueError(f"{name} is not JSON")


def _named(name: str, text: str, known: list[str]) -> str:
    """Scrub the text of a value under the key name, as named does in internal/scrub."""
    if not name:
        return scrub(text, known)
    prefix = name + ": "
    out = scrub(prefix + text, known)
    if out.startswith(prefix):
        return out[len(prefix) :]
    return scrub(text, known)


def _scrub_value(value: Any, name: str, known: list[str]) -> str:
    if isinstance(value, _Members):
        members = [
            go_json(scrub(key, known)) + ":" + _scrub_value(item, key, known) for key, item in value
        ]
        return "{" + ",".join(members) + "}"
    if isinstance(value, list):
        return "[" + ",".join(_scrub_value(item, "", known) for item in value) + "]"
    if isinstance(value, _Number):
        return str(value)
    if isinstance(value, str):
        return go_json(_named(name, value, known))
    return go_json(value)


def scrub_json(text: str, known: Iterable[str] = ()) -> str:
    """Return the JSON text with each string scrubbed, as scrub.JSON does in Go.

    Each key passes scrub, and each value passes scrub with its key before it. A number,
    true, false and null stay. The keys keep their order.

    Args:
        text: One JSON value.
        known: The secret values that the control plane registered with scrub.Add.

    Raises:
        ValueError: The text is not one JSON value.
    """
    return _scrub_value(_decode(text), "", list(known))


def _decode(text: str) -> Any:
    """Decode one JSON value with its members in order and the text of each number."""
    return json.loads(
        text,
        object_pairs_hook=_Members,
        parse_int=_Number,
        parse_float=_Number,
        parse_constant=_no_constant,
    )


# cutMark and the pattern replacement of internal/scrub/cut.go.
CUT_MARK = "..."
REPLACEMENT = r"\[REDACTED(?:-[A-Z]+)*\]"
_REPLACEMENT = re.compile(REPLACEMENT)


def cut(text: str, limit: int, known: Iterable[str] = ()) -> str:
    """Return text scrubbed and cut to at most limit bytes, with "...", as scrub.Cut does.

    The scrub goes first, so a cut cannot split a secret. The cut does not split a character
    or a replacement such as [REDACTED]: when the limit falls inside a replacement, the cut
    goes before it.

    Args:
        text: The text that a role reads.
        limit: The limit in bytes of UTF-8.
        known: The secret values that the control plane registered with scrub.Add.
    """
    text = scrub(text, known)
    raw = text.encode("utf-8")
    if len(raw) <= limit:
        return text
    end = len(raw[:limit].decode("utf-8", errors="ignore"))
    for found in _REPLACEMENT.finditer(text):
        if found.start() < end < found.end():
            end = found.start()
            break
    return text[:end] + CUT_MARK


# endOfThinking of internal/agent/answer.go.
END_OF_THINKING = "</think>"


def object_span(text: str) -> tuple[int, int] | None:
    """Return the start and the end of the object that firstObject reads, as objectSpan does.

    When an object starts after the last mark END_OF_THINKING, that object is read. When no
    object starts after the last mark, the text before the mark is read.

    Args:
        text: The answer of a model.

    Returns:
        The start and the end of the object, or None when the answer has no brace or the
        object that starts at the first brace is not complete.
    """
    offset = 0
    before, mark, after = text.rpartition(END_OF_THINKING)
    if mark and "{" in after:
        offset, text = len(before) + len(mark), after
    elif mark:
        text = before
    start = text.find("{")
    if start < 0:
        return None
    try:
        _, end = json.JSONDecoder(parse_constant=_no_constant).raw_decode(text, start)
    except ValueError:
        return None
    return offset + start, offset + end


def _scrub_text(text: str, known: list[str]) -> str:
    """Scrub each part of text between two marks END_OF_THINKING, as scrubText does."""
    return END_OF_THINKING.join(scrub(part, known) for part in text.split(END_OF_THINKING))


def _unless_same(written: str, scrubbed: str) -> str:
    """Return the JSON text of the model when the scrub changed no token, as unlessSame does."""
    return written if _decode(written) == _decode(scrubbed) else scrubbed


def scrub_answer(content: str, known: Iterable[str] = ()) -> str:
    """Return an answer or the arguments of a tool call as scrubAnswer gives them in Go.

    An answer that is one JSON value passes scrub_json whole. Otherwise the object that
    firstObject reads passes scrub_json, and the text around it passes scrub, each part
    between two marks END_OF_THINKING alone. JSON that holds no secret stays as it is.

    Args:
        content: The answer of the model, or the JSON text of the arguments of a tool call.
        known: The secret values that the control plane registered with scrub.Add.
    """
    known = list(known)
    try:
        return _unless_same(content, scrub_json(content, known))
    except ValueError:
        pass
    span = object_span(content)
    if span is None:
        return _scrub_text(content, known)
    start, end = span
    whole = content[start:end]
    return (
        _scrub_text(content[:start], known)
        + _unless_same(whole, scrub_json(whole, known))
        + _scrub_text(content[end:], known)
    )


# The characters that encoding/json escapes and json.dumps with ensure_ascii=False does not.
_GO_JSON_ESCAPES = [
    ("<", "\\u003c"),
    (">", "\\u003e"),
    ("&", "\\u0026"),
    ("\u2028", "\\u2028"),
    ("\u2029", "\\u2029"),
]


def go_json(value: Any) -> str:
    """Encode a value as encoding/json does: compact, with <, >, &, U+2028 and U+2029 escaped.

    Go sorts the keys of a map and keeps the field order of a struct. The caller gives
    dictionaries in the order that Go would write; use sorted_map for a Go map.
    """
    encoded = json.dumps(value, separators=(",", ":"), ensure_ascii=False)
    for char, escape in _GO_JSON_ESCAPES:
        encoded = encoded.replace(char, escape)
    return encoded


def sorted_map(value: dict[str, Any]) -> dict[str, Any]:
    """Return the dictionary with its keys in the order that Go writes a map."""
    return dict(sorted(value.items()))
