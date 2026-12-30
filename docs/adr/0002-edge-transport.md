# ADR 0002: Edge and transport

**2026-12-30. Accepted for the lab.** Work package GIT-011.

## Decision

Traefik 3.8 serves HTTP/3, HTTP/2 and HTTP/1.1 on one port number. HTTP/3 ends at the edge; behind it
is plain HTTP on a private network. Git uses HTTP/2, HTTP/1.1 or SSH, because Git has no HTTP/3.

- **No early data.** A resumed TLS 1.3 connection can carry a request that an attacker may replay.
  Traefik never accepts it over QUIC, and its tickets allow 0 bytes over TCP. Both are tested, with a
  second server that does accept early data to show the test would notice.
- **Request time limit of one hour.** Traefik's default of 60 seconds covers the whole request, body
  included. In the lab it ended a slow LFS upload after 61 seconds with 502 or 504. Long limits help
  slow attackers as well, so one address gets 100 requests at a time for each route (the two names, and the
  paths for signing in), and then the status 429. On a server, the firewall also stops an address at 200 TCP
  connections, because a connection without a request can last as long.
- **HTTP/3 has a weaker limit.** The firewall can't count its connections, because one UDP port can carry any
  number of them, and each costs Traefik about 80 KB. So it limits how fast an address can begin new ones: at most
  about 5 a second, or 3 for an ordinary client, after about 30 at once. Whoever gets none can use TCP. An address
  that keeps them all in use still gets to 1 GB in less than an hour, and then Traefik starts again. If the network
  card or the host of a virtual server joins UDP packets, the firewall counts them as one, and it goes faster.
- **One address gets at most ten attempts to sign in a minute.** This counts every form that takes a password or a
  code. An address that keeps trying gets one a minute, until it is quiet for a minute. People behind the same address
  share this. Somebody with many addresses can still guess faster, so a second factor matters.
- **Requests for tokens are limited too**, because the forge spends about 60 ms on each, also on nonsense: 30 at once
  for one address, then one in ten seconds. Giteon's own go to the forge directly and don't count.
- **What the limits don't stop:** an attack from many addresses, and somebody who forges packets from another
  address to use up its 200 connections. With HTTP/3 the forger gains little, because clients fall back to TCP.
- **Public certificates from Let's Encrypt**, only on a server that is open. The authority checks a name by
  connecting to port 443, so there is no DNS password on the server. Traefik asks when it starts. By its
  source, it also looks every day, and renews 30 days before a certificate ends. If the first request fails, it
  doesn't ask again until it is restarted.
- **TLS 1.2 and later**, certificates only for known names, no HSTS until the domain is settled.
- **Lookalike headers are dropped**, such as `X_Forwarded_For`.
- **The access log has protocol, status and timing only.** Paths name private repositories. Forgejo's own
  line per request is switched off for the same reason.
- **No Docker socket.** Routes come from a file.

## Notes for a real host

- Don't publish an IPv6 address before UDP and TCP 443 answer on it. In the lab, Chrome tried IPv6
  first for QUIC and did not fall back to IPv4. The firewall counts and opens IPv4 only, so it needs a change too.
- Raise `net.core.rmem_max` and `wmem_max` as quic-go recommends. The server playbook does.
- Open UDP 443 at the provider and on the host, then check with `curl --http3-only`. An `Alt-Svc`
  header proves nothing.

## Not measured

Nothing here says HTTP/3 is faster. The comparison under delay and loss (docket, section 3.4) is still to
do.
