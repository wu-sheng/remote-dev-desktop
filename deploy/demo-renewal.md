# Demo certificate renewal through acme-dns

The demo certificate (Certbot name `aoe-demos`) covers only the wildcard `*.<demo name>`, not
the demo name itself, and Let's Encrypt checks wildcard names by DNS-01 only. `deploy/aoe-demos-auth` is the Certbot
manual-auth hook that answers the challenge through a hosted [acme-dns](https://github.com/joohoi/acme-dns)
account at `auth.acme-dns.io`, so renewals never edit the main DNS zone. The demo name is
`DOMAIN` at the top of the hook. `deploy/52-aoe-haproxy-demos` is the deploy hook that installs
each renewed certificate for HAProxy.

## One-time setup

1. Register one acme-dns account and save the raw JSON that `/register` returned (`username`,
   `password`, `subdomain`, `fulldomain`, `allowfrom`) as
   `/etc/letsencrypt/aoe-demos-acme-dns.json`, owned by `root:root` with mode `600`. Never
   commit, print or paste it. If `allowfrom` is set to the VM's current egress IP, acme-dns
   refuses updates from any other address, so a later IP change may require a new
   registration, a new credentials file and a new CNAME.
2. At the DNS provider, delegate the challenge name with one CNAME:
   `_acme-challenge.<demo name>` → `<subdomain>.auth.acme-dns.io.` Keep this CNAME for every
   future renewal. Delete any TXT record that was created by hand at `_acme-challenge.<demo name>`:
   a name with a CNAME may hold no other records.
3. Install `dig` (`/usr/bin/dig`, Debian and Ubuntu package `bind9-dnsutils`) and the hook:

   ```sh
   sudo install -m 755 -o root -g root deploy/aoe-demos-auth /usr/local/sbin/aoe-demos-auth
   ```

4. Point the certificate at the hook. `reconfigure` saves the new settings only after a dry-run
   renewal with them succeeds; a second dry run checks the saved renewal:

   ```sh
   sudo certbot reconfigure --cert-name aoe-demos \
     --manual-auth-hook /usr/local/sbin/aoe-demos-auth --preferred-challenges dns
   sudo certbot renew --cert-name aoe-demos --dry-run
   ```

No cleanup hook is needed: acme-dns keeps the two latest TXT values and drops older ones. Certbot's renewal timer runs renewals from then on.

## What the hook checks

Certbot runs it as root once per name. It stops with an error, before anything is sent, when:

- `CERTBOT_DOMAIN` or `CERTBOT_IDENTIFIER` is anything other than the demo name, with or without
  a `*.` prefix, or `CERTBOT_VALIDATION` is not 43 base64url characters;
- the credentials file is a symlink, not a regular file, not owned by root, open to group or
  others, larger than 4 KiB, or malformed, or its `fulldomain` is not `subdomain` +
  `.auth.acme-dns.io`;
- `_acme-challenge.<demo name>` is not a CNAME to that `fulldomain` (looked up with the system
  resolver).

It then posts `{"subdomain", "txt"}` to `https://auth.acme-dns.io/update` with the `X-Api-User`
and `X-Api-Key` headers: certificate and host name verified, TLS 1.2 or later, no proxy, no
redirects followed, 15 s per network step. It waits up to 2 minutes until every authoritative
server of `auth.acme-dns.io` answers with the new value (`dig +norecurse`), and after the last
name waits 30 s more for Let's Encrypt's resolvers. A run stops after 5 minutes at most.

The hook's output goes to Certbot's log (`/var/log/letsencrypt/`). Its messages name the
failed step only. Credentials never appear in output, logs or any command line.

## Installing renewals for HAProxy

Install the deploy hook where Certbot runs it after every renewal:

```sh
sudo install -m 755 -o root -g root deploy/52-aoe-haproxy-demos \
  /etc/letsencrypt/renewal-hooks/deploy/52-aoe-haproxy-demos
```

It acts only when `RENEWED_LINEAGE` is `/etc/letsencrypt/live/aoe-demos` and exits quietly for
other certificates. With umask 077 it stages `fullchain.pem` + `privkey.pem` in
`/etc/haproxy/aoe/`, checks with `openssl x509 -checkhost` that the certificate covers a name
under the wildcard (`CHECK_HOST` in the hook), and renames the staged file over
`/etc/haproxy/aoe/demos.pem` (root, mode 600). It then runs `haproxy -c -q -f
/etc/haproxy/haproxy.cfg`; if that fails, it puts the previous `demos.pem` back and exits with an
error, otherwise it reloads HAProxy gracefully (`systemctl reload haproxy.service`). HAProxy's
config has to load `demos.pem` for the check to cover it.

## Tests

The tests use a fake `dig`, a fake HTTPS connection and made-up credentials for the auth hook,
and throwaway certificates with a fake `haproxy` and `systemctl` for the deploy hook; nothing
reaches the network or `/etc`:

```sh
scripts/bounded python3 -m unittest discover -s haproxy -p 'test_*.py'
```

On the VM, after both hooks are installed and the certificate reconfigured, this dry run
renews against the staging server and then runs the deploy hook on the current live
certificate, which reinstalls it and reloads HAProxy:

```sh
sudo certbot renew --cert-name aoe-demos --dry-run --run-deploy-hooks
```
