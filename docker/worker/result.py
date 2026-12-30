"""Check what an agent says about itself: result.py <agent's file> <checked file>.

Writes the fields of runner.Result, and only those, to the checked file. When
the agent's file is missing or wrong, prints what to tell the agent and exits 1.
"""

import json
import sys


def check(path):
    try:
        with open(path) as f:
            said = json.load(f)
    except FileNotFoundError:
        return None, "You stopped without writing your result file."
    except (OSError, ValueError) as e:
        return None, f"Your result file is not valid JSON: {e}."
    if not isinstance(said, dict):
        return None, "Your result file is not a JSON object."
    result = {}
    for key in ("outcome", "title", "body", "note"):
        value = said.get(key) or ""
        if not isinstance(value, str):
            return None, f'"{key}" in your result file is not a string.'
        result[key] = value.strip()
    if result["outcome"] not in ("done", "blocked"):
        return None, '"outcome" in your result file is neither "done" nor "blocked".'
    if result["outcome"] == "done" and not result["title"]:
        return None, 'Your result file has no "title" for the pull request.'
    if result["outcome"] == "blocked" and not result["note"]:
        return None, 'Your result file says "blocked" but its "note" does not say why.'
    result["title"] = " ".join(result["title"].split())
    return result, None


result, problem = check(sys.argv[1])
if problem:
    print(problem)
    sys.exit(1)
with open(sys.argv[2], "w") as f:
    json.dump(result, f, indent=2)
