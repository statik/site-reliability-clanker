#!/usr/bin/env python3
"""Print free TCP ports on 127.0.0.1, so that two verify scripts can run at the same time.

Usage: free_ports.py [COUNT] [--span N]

It prints COUNT lines. Each line is the first of N consecutive ports (default 1) that were
free when the script ran. The ports of one run do not overlap. It picks them at random in
20000 to 39999, away from the ports that the system gives to outgoing connections. It exits
with 1 and a message when it finds no free ports after 200 tries.
"""

import argparse
import random
import socket
import sys

LOW, HIGH, TRIES = 20000, 39999, 200


def is_free(port: int) -> bool:
    """Report whether nothing listens on the port of 127.0.0.1 now."""
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        try:
            sock.bind(("127.0.0.1", port))
        except OSError:
            return False
    return True


def find(count: int, span: int) -> list[int]:
    """Return count first ports of spans that do not overlap and are free."""
    found: list[int] = []
    used: set[int] = set()
    for _ in range(TRIES):
        first = random.randint(LOW, HIGH - span)
        ports = set(range(first, first + span))
        if ports & used or not all(is_free(port) for port in ports):
            continue
        found.append(first)
        used |= ports
        if len(found) == count:
            return found
    raise SystemExit(
        f"free_ports: no {count} free spans of {span} ports in {LOW}-{HIGH}"
    )


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("count", nargs="?", type=int, default=1)
    parser.add_argument("--span", type=int, default=1)
    args = parser.parse_args()
    if args.count < 1 or args.span < 1:
        sys.exit("free_ports: COUNT and --span must be 1 or more")
    for first in find(args.count, args.span):
        print(first)


if __name__ == "__main__":
    main()
