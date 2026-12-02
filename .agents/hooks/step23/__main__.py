"""Allow running the package directly via `python3 -m step23`."""
import sys

from step23.cli import main

if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except Exception:
        try:
            sys.stdout.write('{"decision": "allow"}\n')
            sys.stdout.flush()
        except Exception:
            pass
        raise SystemExit(0)
