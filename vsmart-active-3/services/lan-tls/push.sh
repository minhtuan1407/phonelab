#!/bin/bash
# Run on the Algo host as root. Only send the two leaf bundles to the pinned Vsmart.
set -euo pipefail
dir=/etc/vsmart-lan-tls
store=/var/lib/docker/volumes/caddy-public_caddy_data/_data/caddy/certificates
for service in camera photo; do
    host=$service.lab.example.org
    files=("$store"/*/"$host/$host.crt")
    [[ ${#files[@]} -eq 1 && -r ${files[0]} ]]
    crt=${files[0]}
    openssl x509 -in "$crt" -noout -checkhost "$host" -checkend 3600 >/dev/null
    cat "$crt" "${crt%.crt}.key" | ssh -T -F /dev/null -i "$dir/push" \
        -o BatchMode=yes -o IdentitiesOnly=yes -o ConnectTimeout=10 \
        -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$dir/hosts" \
        -o HostKeyAlgorithms=ssh-ed25519 root@10.77.0.12 "$service"
done
