#!/usr/bin/env python3
"""Prepare the versioned ZeroClaw policy while retaining its private account grant."""

import argparse
import json
import os
import re
import tempfile
import tomllib
from pathlib import Path


def render_configuration(template: str, previous: str) -> str:
    source = tomllib.loads(template)
    current = tomllib.loads(previous)
    try:
        peers = current['peer_groups']['telegram_home']['external_peers']
    except (KeyError, TypeError) as error:
        raise ValueError('Existing Telegram account grant is missing.') from error
    if not isinstance(peers, list) or any(
        not isinstance(peer, str) or not peer.strip() or peer.strip() == '*'
        for peer in peers
    ):
        raise ValueError('Existing Telegram account grant is invalid.')
    if source.get('peer_groups', {}).get('telegram_home', {}).get('external_peers') != []:
        raise ValueError('The source template must have an empty account grant.')
    pattern = r'(?m)^external_peers\s*=\s*\[\s*\]\s*$'
    if len(re.findall(pattern, template)) != 1:
        raise ValueError('The source template must have exactly one account grant slot.')
    rendered = re.sub(pattern, lambda _: 'external_peers = ' + json.dumps(peers, ensure_ascii=False), template)
    tomllib.loads(rendered)
    return rendered


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--existing', required=True, type=Path)
    parser.add_argument('--output', required=True, type=Path)
    parser.add_argument('--template', type=Path,
                        default=Path(__file__).resolve().parents[1] / 'zeroclaw/config.toml')
    args = parser.parse_args()
    rendered = render_configuration(args.template.read_text(), args.existing.read_text())
    # Atomic replacement also makes an existing permissive output private.
    with tempfile.NamedTemporaryFile(mode='w', dir=args.output.parent,
                                     prefix='.zeroclaw-', delete=False) as output:
        temporary = Path(output.name)
        try:
            os.fchmod(output.fileno(), 0o600)
            output.write(rendered)
            output.flush()
            os.fsync(output.fileno())
            os.replace(temporary, args.output)
        finally:
            temporary.unlink(missing_ok=True)
    print('Prepared private configuration; existing account grant retained.')


if __name__ == '__main__':
    main()
