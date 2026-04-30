#!/usr/bin/env python3
"""Check local Markdown links in the maintained onboarding documentation."""
import re
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
FILES = [ROOT / "README.md", ROOT / "CONTRIBUTING.md"] + [
    ROOT / "docs" / name
    for name in [
        "README.md", "GETTING_STARTED.md", "DEVELOPER_GUIDE.md",
        "ARCHITECTURE.md", "API_REFERENCE.md", "CONFIGURATION.md",
        "TESTING.md", "TROUBLESHOOTING.md", "OPEN_SOURCE_READINESS.md",
    ]
]
errors = []
for file in FILES:
    if not file.is_file():
        errors.append(f"missing guide: {file.relative_to(ROOT)}")
        continue
    for target in re.findall(r"\[[^\]]*\]\(([^)]+)\)", file.read_text()):
        if target.startswith(("https://", "http://", "mailto:", "#")):
            continue
        path = target.split("#", 1)[0]
        if path and not (file.parent / path).exists():
            errors.append(f"{file.relative_to(ROOT)}: missing local link {target}")
if errors:
    raise SystemExit("\n".join(errors))
print(f"PASS local links in {len(FILES)} onboarding documents (external URLs/anchors not checked)")
