#!/usr/bin/env python3
"""Keep engineering jargon and interaction anti-patterns out of everyday web copy.

The everyday surface here is web/src: values in i18n/locales, JSX text and display attributes,
and literals passed to toast/error/notification helpers. Imports, comments, translation keys,
tests, mocks and other string expressions are not display copy. Explicitly listed diagnostic
views are exempt. Source files are also checked for window.confirm calls and for hard-coded
Chinese backend errors (a backend/request word plus a failure word); translated catalog values
are not hard-coded errors. Raw issue links in URL fragments and CSS colour values are not copy
violations.

Existing findings are recorded per file in everyday_copy_baseline.json. Counts may stay or fall,
never rise. With --base or CI_BASE_SHA, a changed file is also held to its merge-base count so it
cannot refill room left by an earlier cleanup. --update only lowers the committed baseline.
"""
import argparse
import bisect
from dataclasses import dataclass
import json
import os
from pathlib import Path
import re
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ratchet_base  # noqa: E402


def _source_root():
    configured = os.environ.get("PERSONA_CI_SOURCE_ROOT")
    if configured:
        if not Path(configured).is_absolute():
            raise ValueError("PERSONA_CI_SOURCE_ROOT must be absolute")
        return Path(configured)
    return Path(__file__).resolve().parents[2]


ROOT = _source_root()
SOURCE = "web/src"
LOCALES = SOURCE + "/i18n/locales"
BASELINE_REL = "scripts/ci/everyday_copy_baseline.json"
SUFFIXES = (".ts", ".tsx", ".js", ".jsx", ".mts", ".mjs")
# These are deliberately exact views, not directory-wide or name-fragment exemptions.
ALLOWLIST = {
    "web/src/views/chat/BotmuxMessages.tsx",
    "web/src/views/settings/DevExportDialog.tsx",
    "web/src/views/settings/DevModeSettings.tsx",
}
ALLOWLIST_LOCALES = re.compile(r"^" + re.escape(LOCALES) + r"/[^/]+/(?:chat-botmux|settings-devmode)\.json$")
JARGON = tuple(re.compile(r"(?<![A-Za-z0-9_])" + word + r"(?![A-Za-z0-9_])", re.IGNORECASE)
               for word in ("herdr", "Orca", "botmux", "personad"))
ISSUE = re.compile(r"(?<![A-Za-z0-9_])#\d+(?![A-Za-z0-9_])")
URL_BEFORE_FRAGMENT = re.compile(r"(?:https?://|/)[^\s]*$")
CSS_HEX = re.compile(r"#[0-9a-fA-F]{3}(?:[0-9a-fA-F]|[0-9a-fA-F]{3}|[0-9a-fA-F]{5})?")
CSS_BEFORE = re.compile(r"(?:^|[;{])\s*(?:color|background(?:-color)?|border-color)\s*:\s*$", re.IGNORECASE)
CONFIRM = re.compile(r"\bwindow\s*\.\s*confirm\s*\(")
CJK = re.compile(r"[㐀-䶿一-鿿]")
BACKEND = re.compile(r"服务器|后端|网络|请求|响应|服务|连接|登录|认证|授权|加载|保存|提交|删除|更新|创建|获取|操作|API")
FAILURE = re.compile(r"失败|错误|异常|超时|拒绝|不可用|无法|未能|无效|不存在|未响应|断开")
DISPLAY_ATTRIBUTE = re.compile(
    r"(?:aria-label|alt|title|placeholder|label|description|message|tooltip)\s*=\s*(?:\{\s*)?$", re.IGNORECASE)
DISPLAY_ATTRIBUTE_EXPRESSION = re.compile(
    r"(?:aria-label|alt|title|placeholder|label|description|message|tooltip)\s*=\s*\{[^{}]*$", re.IGNORECASE)
DISPLAY_CALL_START = re.compile(
    r"\b(?:set(?:Error|Message)|toast(?:\s*\.\s*\w+)?|notify|alert|confirm|show(?:Toast|Message|Error))\s*\(")
TRANSLATION_CALL = re.compile(r"\b(?:t|tRich)\s*\([^(),]*$")
JSON_STRING = re.compile(r'"(?:\\.|[^"\\])*"')


class CopyError(Exception):
    """The check could not run because its baseline is malformed."""


@dataclass
class Literal:
    start: int
    end: int
    value: str
    line: int


@dataclass
class Finding:
    rule: str
    line: int
    text: str


def _blank(chars, start, end):
    for at in range(start, end):
        if chars[at] != "\n":
            chars[at] = " "


def _regex_starts(text, code, at):
    """Enough JavaScript context to keep quotes inside a regexp from looking like strings."""
    if at + 1 >= len(text) or text[at + 1] in "=>":
        return False
    previous = at - 1
    while previous >= 0 and code[previous].isspace():
        previous -= 1
    if previous < 0:
        return True
    if code[previous] == "<" and text[at + 1:at + 2].isalpha():
        return False  # a JSX closing tag
    if code[previous] in "([{=,:;!?&|+-*%^~<>":
        return True
    start = previous
    while start >= 0 and code[start].isalpha():
        start -= 1
    return "".join(code[start + 1:previous + 1]) in {"return", "case", "throw", "else", "do", "typeof", "yield", "await"}


def _lex(text):
    """Return code with comments/literals blanked, and JavaScript string/template literals.

    Template expressions remain code, so nested calls and literals are still checked. This is a
    small lexer, not a parser: display context is decided separately from the literal's surroundings.
    """
    code = list(text)
    starts = [0] + [match.end() for match in re.finditer("\n", text)]
    literals, templates = [], []
    i, size = 0, len(text)

    def add_literal(start, end, parts):
        literals.append(Literal(start, end, "".join(parts), bisect.bisect_right(starts, start)))

    while i < size:
        if templates and not templates[-1]["expr"]:
            current = templates[-1]
            if text[i] == "\\":
                _blank(code, i, min(size, i + 2))
                i += 2
            elif text[i] == "`":
                current["parts"].append(text[current["segment"]:i])
                _blank(code, i, i + 1)
                add_literal(current["start"], i + 1, current["parts"])
                templates.pop()
                i += 1
            elif text.startswith("${", i):
                current["parts"].append(text[current["segment"]:i])
                _blank(code, i, i + 2)
                current.update(expr=True, depth=0, segment=i + 2)
                i += 2
            else:
                _blank(code, i, i + 1)
                i += 1
            continue
        if text.startswith("//", i):
            end = text.find("\n", i)
            end = size if end < 0 else end
            _blank(code, i, end)
            i = end
            continue
        if text.startswith("/*", i):
            end = text.find("*/", i + 2)
            end = size if end < 0 else end + 2
            _blank(code, i, end)
            i = end
            continue
        if text[i] in "'\"":
            quote, start = text[i], i
            i += 1
            while i < size:
                if text[i] == "\\":
                    i += 2
                elif text[i] == quote:
                    i += 1
                    break
                elif text[i] == "\n":
                    break
                else:
                    i += 1
            _blank(code, start, min(i, size))
            add_literal(start, i, [text[start + 1:max(start + 1, i - 1)] if i <= size and text[i - 1:i] == quote
                                   else text[start + 1:i]])
            continue
        if text[i] == "`":
            _blank(code, i, i + 1)
            templates.append({"start": i, "parts": [], "segment": i + 1, "expr": False, "depth": 0})
            i += 1
            continue
        if text[i] == "/" and _regex_starts(text, code, i):
            start, i, klass = i, i + 1, False
            while i < size and text[i] != "\n":
                if text[i] == "\\":
                    i += 2
                elif text[i] == "[":
                    klass, i = True, i + 1
                elif text[i] == "]":
                    klass, i = False, i + 1
                elif text[i] == "/" and not klass:
                    i += 1
                    while i < size and text[i].isalpha():
                        i += 1
                    break
                else:
                    i += 1
            _blank(code, start, min(i, size))
            continue
        if templates and templates[-1]["expr"]:
            current = templates[-1]
            if text[i] == "{":
                current["depth"] += 1
            elif text[i] == "}":
                if current["depth"] == 0:
                    current.update(expr=False, segment=i + 1)
                    _blank(code, i, i + 1)
                    i += 1
                    continue
                current["depth"] -= 1
        i += 1
    return "".join(code), literals


def _inside_display_call(code, start):
    """Whether any feedback-helper call still has an open parenthesis at this literal."""
    prefix = code[max(0, start - 2000):start]
    for match in DISPLAY_CALL_START.finditer(prefix):
        opening = prefix.find("(", match.start(), match.end())
        depth = 0
        for char in prefix[opening:]:
            if char == "(":
                depth += 1
            elif char == ")":
                depth -= 1
                if depth == 0:
                    break  # this helper ended before the literal; later open calls are unrelated
        if depth > 0:
            return True
    return False


def _display_context(code, literal):
    before = code[max(0, literal.start - 500):literal.start]
    after = code[literal.end:literal.end + 500]
    if DISPLAY_ATTRIBUTE.search(before):
        return True  # includes JSX nested inside tRich, whose own key is not display copy
    if TRANSLATION_CALL.search(before):
        return False
    if _inside_display_call(code, literal.start) or DISPLAY_ATTRIBUTE_EXPRESSION.search(before):
        return True
    # A direct JSX child value, or a branch of its ternary/logical expression. Conditions, member
    # lookups and arbitrary function arguments are code, even when their result is rendered.
    if not re.search(r"(?:>|})\s*\{[^{}]*$", before) or not re.match(r"[^{}]*\}\s*</?(?:[A-Za-z]|>)", after):
        return False
    if re.search(r"(?:\{|\?|:|&&|\|\|)\s*$", before) and not re.match(r"\s*(?:===|!==|==|!=|\])", after):
        return True
    return False


JSX_TEXT = re.compile(r"(?<!=)>([^<>]+?)(?=</?(?:[A-Za-z]|>))")
JS_CODE = re.compile(r"=>|===|!==|\s[?:]\s|&&|\|\||\b(?:const|return|function|import|export)\s+[^<>]*;"
                     r"|\b(?:if|for|while|switch)\s*\(")


def _jsx_texts(code):
    """Candidate JSX text, excluding arrow/generic/code spans and blanking child expressions.

    A source lexer is deliberately not a full TypeScript parser. Requiring a paired JSX tag and
    rejecting JavaScript operators keeps types, ternaries and member lookups out of this stream.
    """
    for match in JSX_TEXT.finditer(code):
        value = match.group(1)
        if JS_CODE.search(value):
            continue
        chars, depth, expression_start, segment_start = list(value), 0, None, 0
        static_ranges = []
        for i, char in enumerate(value):
            if char == "{":
                if depth == 0:
                    if i > segment_start:
                        static_ranges.append((match.start(1) + segment_start, match.start(1) + i))
                    expression_start = i
                depth += 1
            elif char == "}" and depth:
                depth -= 1
                if depth == 0:
                    _blank(chars, expression_start, i + 1)
                    segment_start = i + 1
        if depth == 0 and segment_start < len(value):
            static_ranges.append((match.start(1) + segment_start, match.end(1)))
        value = "".join(chars)
        if value.strip():
            yield code.count("\n", 0, match.start(1)) + 1, value, static_ranges


def _css_colour(value, match, key):
    if not CSS_HEX.fullmatch(match.group(0)):
        return False
    if key and (key.lower() in {"color", "colour", "background", "backgroundcolor", "bordercolor"}
                or key.lower().endswith(("_color", "_colour"))):
        return True
    return bool(CSS_BEFORE.search(value[:match.start()]))


def _copy_hits(value, line, display=True, key=None, include_chinese=True):
    found = []
    if display:
        for pattern in JARGON:
            for match in pattern.finditer(value):
                found.append(Finding("engineering jargon", line, match.group(0)))
        for match in ISSUE.finditer(value):
            if URL_BEFORE_FRAGMENT.search(value[:match.start()]) or _css_colour(value, match, key):
                continue
            found.append(Finding("raw issue number", line, match.group(0)))
    # Short parser tokens such as "API 错误：" are data, not an error message. In an explicit display
    # context even a short message counts; elsewhere require at least three CJK characters.
    if include_chinese and CJK.search(value) and BACKEND.search(value) and FAILURE.search(value) and (display or len(CJK.findall(value)) >= 3):
        found.append(Finding("hard-coded Chinese backend error", line, value.strip()[:80]))
    return found


def catalog_findings(text):
    """JSON string values are copy; keys and locale metadata are not. Only flat key context is needed for colours."""
    found, key = [], None
    for match in JSON_STRING.finditer(text):
        value = json.loads(match.group(0))
        following = text[match.end():].lstrip()
        if following.startswith(":"):
            key = value
            continue
        line = text.count("\n", 0, match.start()) + 1
        found.extend(_copy_hits(value, line, key=key, include_chinese=False))
    return found


def source_findings(text):
    code, literals = _lex(text)
    found = []
    for literal in literals:
        display = _display_context(code, literal)
        found.extend(_copy_hits(literal.value, literal.line, display=display))
    jsx = list(_jsx_texts(code))
    call_code = list(code)
    for line, value, static_ranges in jsx:
        found.extend(_copy_hits(value, line))
        for start, end in static_ranges:
            _blank(call_code, start, end)
    for match in CONFIRM.finditer("".join(call_code)):
        found.append(Finding("window.confirm", code.count("\n", 0, match.start()) + 1, "window.confirm"))
    return sorted(found, key=lambda item: (item.line, item.rule, item.text))


def findings(path, text):
    return catalog_findings(text) if path.endswith(".json") else source_findings(text)


def count_findings(text):
    """changed_ratchets supplies a blob without its path; valid JSON objects/arrays are catalogs."""
    try:
        data = json.loads(text)
    except (json.JSONDecodeError, ValueError):
        return len(source_findings(text))
    return len(catalog_findings(text)) if isinstance(data, (dict, list)) else len(source_findings(text))


def is_test(path):
    name = path.rsplit("/", 1)[-1]
    return (".test." in name or ".spec." in name or ".mock." in name or name.endswith(".d.ts")
            or re.match(r"^mock[\w-]*\.[cm]?[jt]sx?$", name) is not None
            or any(part in {"__tests__", "__mocks__", "fixtures", "testdata"} for part in path.split("/")[:-1]))


def allowlisted(path):
    return path in ALLOWLIST or ALLOWLIST_LOCALES.fullmatch(path) is not None


def covers(path):
    if not path.startswith(SOURCE + "/") or "node_modules" in path.split("/") or is_test(path) or allowlisted(path):
        return False
    if path.startswith(LOCALES + "/"):
        return path.endswith(".json") and not path.endswith("/_meta.json")
    return os.path.splitext(path)[1] in SUFFIXES


def scan(root):
    root = Path(root)
    counts, base = {}, root / SOURCE
    if not base.is_dir():
        return counts
    for path in sorted(base.rglob("*")):
        if not path.is_file():
            continue
        rel = path.relative_to(root).as_posix()
        if covers(rel):
            found = len(findings(rel, path.read_text(encoding="utf-8", errors="replace")))
            if found:
                counts[rel] = found
    return counts


def render(counts):
    return json.dumps({path: count for path, count in sorted(counts.items()) if count > 0}, indent=1, sort_keys=True) + "\n"


def parse_baseline(text, label):
    try:
        data = json.loads(text)
    except json.JSONDecodeError as error:
        raise CopyError("everyday copy ratchet: {0} is not valid JSON ({1})".format(label, error.msg))
    if not isinstance(data, dict):
        raise CopyError("everyday copy ratchet: {0} must be a JSON object of file to count".format(label))
    counts = {}
    for key, value in data.items():
        if not isinstance(key, str) or not covers(key):
            raise CopyError("everyday copy ratchet: {0} has a key outside the checked everyday surface: {1!r}".format(label, key))
        if isinstance(value, bool) or not isinstance(value, int) or value < 0:
            raise CopyError("everyday copy ratchet: {0} count for {1} must be a non-negative integer".format(label, key))
        if value > 0:
            counts[key] = value
    return counts


def violations(actual, baseline):
    return [
        "{0}: {1} everyday-copy violation(s), baseline {2}; use plain localized copy, an accessible dialog instead "
        "of window.confirm, and keep genuine diagnostic views in the explicit allowlist; existing findings may only "
        "be removed".format(path, got, baseline.get(path, 0))
        for path, got in sorted(actual.items()) if got > baseline.get(path, 0)
    ]


def lowerable(actual, baseline):
    return ["{0}: {1} everyday-copy violation(s), baseline {2}".format(path, actual.get(path, 0), allowed)
            for path, allowed in sorted(baseline.items()) if actual.get(path, 0) < allowed]


def raised_against(current, previous, label):
    """Lines for baseline entries added or raised relative to an earlier baseline."""
    found = []
    for path in sorted(current):
        got = current[path]
        if path not in previous:
            found.append("everyday copy ratchet: baseline adds {0} with {1} violation(s) against {2}; baselines are "
                         "never raised".format(path, got, label))
        elif got > previous[path]:
            found.append("everyday copy ratchet: baseline raises {0} from {1} to {2} against {3}; baselines are never "
                         "raised".format(path, previous[path], got, label))
    return found


def baseline_raised(baseline, merge_base):
    if merge_base is None:
        return []
    text = merge_base.texts([BASELINE_REL]).get(BASELINE_REL)
    if text is None:
        return []  # the change that introduces the baseline has no earlier copy to raise
    previous = parse_baseline(text, merge_base.label + ":" + BASELINE_REL)
    return raised_against(baseline, previous, merge_base.label)


def base_violations(actual, baseline, merge_base):
    if merge_base is None:
        return []
    paths = sorted(path for path in merge_base.changed()
                   if covers(path) and 0 < actual.get(path, 0) <= baseline.get(path, 0))
    if not paths:
        return []
    text = merge_base.texts([BASELINE_REL]).get(BASELINE_REL)
    if text is None:
        return []
    entries = parse_baseline(text, merge_base.label + ":" + BASELINE_REL)
    texts = merge_base.texts(paths)
    found = []
    for path in paths:
        was = count_findings(texts[path]) if path in texts else 0
        if actual[path] > ratchet_base.held(path, baseline[path], entries, was):
            found.append("{0}: {1} everyday-copy violation(s), {2} at the merge base {3} (baseline {4}); a count may "
                         "not rise, even where the baseline still has room".format(path, actual[path], was, merge_base.label,
                                                                                  baseline[path]))
    return found


def check(root, base=None, env=None, notes=None):
    path = Path(root) / BASELINE_REL
    if not path.is_file():
        return ["everyday copy ratchet: baseline missing ({0})".format(BASELINE_REL)]
    actual, baseline = scan(root), parse_baseline(path.read_text(encoding="utf-8"), BASELINE_REL)
    if notes is not None:
        notes.extend(lowerable(actual, baseline))
    try:
        merge_base = ratchet_base.resolve(root, base, env)
        return violations(actual, baseline) + baseline_raised(baseline, merge_base) + base_violations(actual, baseline, merge_base)
    except ratchet_base.BaseError as error:
        raise CopyError("everyday copy ratchet: " + str(error))


def update(root):
    path = Path(root) / BASELINE_REL
    if not path.is_file():
        raise CopyError("everyday copy ratchet: no baseline at {0}; refusing to create one".format(BASELINE_REL))
    old, actual = parse_baseline(path.read_text(encoding="utf-8"), BASELINE_REL), scan(root)
    refusals = ["everyday copy ratchet: refusing to raise {0} from {1} to {2}".format(p, old.get(p, 0), n)
                for p, n in sorted(actual.items()) if n > old.get(p, 0)]
    if refusals:
        return refusals
    rendered = render(actual)
    if path.read_text(encoding="utf-8") != rendered:
        path.write_text(rendered, encoding="utf-8")
        print("everyday copy ratchet: lowered the baseline to {0} file(s)".format(len(actual)))
    else:
        print("everyday copy ratchet: baseline already matches ({0} file(s))".format(len(actual)))
    return []


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", default=str(ROOT), help="repository root (default: this checkout)")
    parser.add_argument("--base", help="base ref for the merge-base limit (default: CI_BASE_SHA; with neither, "
                                       "only the baseline holds)")
    parser.add_argument("--update", action="store_true", help="lower the baseline; refuses to raise or to add a file")
    args = parser.parse_args(argv)
    try:
        notes = []
        problems = update(args.root) if args.update else check(args.root, args.base, notes=notes)
    except CopyError as error:
        print(error, file=sys.stderr)
        return 2
    if problems:
        print("\n".join(problems), file=sys.stderr)
        return 1
    if not args.update:
        ratchet_base.print_notice("everyday copy ratchet", notes, "python3 scripts/ci/everyday_copy_ratchet.py --update")
        baseline = parse_baseline((Path(args.root) / BASELINE_REL).read_text(encoding="utf-8"), BASELINE_REL)
        print("everyday copy ratchet: {0} violation(s) in the baseline, none above it".format(sum(baseline.values())))
    return 0


if __name__ == "__main__":
    sys.exit(main())
