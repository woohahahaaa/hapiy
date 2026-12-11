# hapiy Help

## What hapiy is

Suppose you run several Agent apps on one computer — opencode, Codex, WorkBuddy — and your models were bought from third-party relay stations. Sooner or later a relay station turns unstable; or, on platforms like opencode go that cap usage per account, an account runs out and you have to open another one and switch to a new Key. Every time that happens, you open every Agent app and edit its model config all over again. It is a lot of busywork.

hapiy was originally built to solve exactly this: collect the Base URLs and Keys of all your providers in one place, and hand every Agent app one unified Base URL and token from hapiy. Upstream Keys are only entered into hapiy; Agent apps always use the token hapiy issues. After this one-time setup, switching providers, accounts or Keys happens only inside hapiy.

That makes hapiy a management and forwarding platform for AI models. The forwarding logic is composed of nodes: on the Forwarding rules page you combine nodes into forwarding chains that decide which provider handles each request. Below the canvas sits an active-requests panel, much like your computer's task manager, watching every request an Agent app makes: when a session hangs, you can tell whether the app itself is stuck or something along the network path is, and you can also see how fast the upstream responds.

The main features and flow configuration all live in this panel. The nodes it uses:

| Node | What it does | Typical scenario |
| --- | --- | --- |
| Request entry | The start of a forwarding chain; requests enter here | One chain per source or per purpose |
| Emergency entry | Fallback when no normal entry finds a usable provider; switches back automatically once a normal chain recovers | All relay stations down, temporarily fall back to the official provider |
| Provider | Attach an upstream provider to the chain; requests are forwarded through it (providers are created under Model access) | Several relay stations connected at once, switch anytime |
| Switch | Split requests into two branches (yes / no) by condition | Route by model name or request source |
| Request rewrite | Modify a request before it goes upstream: set or delete fields, add or remove prefixes and suffixes, change case, string / regex replace, move or copy fields | The client sends a wrong parameter and you cannot wait for a fix — correct it yourself |
| Response rewrite | Modify the response after it comes back, before it reaches the client: rename fields, add prefix / suffix, delete fields | Normalize different upstreams' response formats, strip extra fields |
| Concurrency control | Limit requests through a node (at most N per X minutes); extras wait in a queue | Keep from flooding an upstream or tripping its rate limits |
| Failover | When an upstream hangs, slows down or errors more, move to the next usable channel; disable broken channels at the threshold and re-enable them after recovery | A relay station wobbles and traffic moves on its own |
| Log capture | Capture full request / response bodies; off by default, with a timed window | Debug upstream errors: was it the client or the upstream |

Besides nodes, a few features are configured or viewed directly on their own pages:

| Feature | What it does | Typical scenario |
| --- | --- | --- |
| Model access (providers & tokens) | Enter each provider's Base URL, Keys, models and prices under Providers; issue `hk-` tokens on Tokens, with quota limits and enable / disable | Different tokens for different apps or people |
| Channel affinity | Keep a session on the provider + Base URL + Key it used last time | Services that rely on upstream caching or session state |
| Usage records & cost stats | Token, cache and cost accounting in one place, converted with exchange rates | Relay stations price differently; see where the money goes |
| Agent takeover | Hand Agent config files over to hapiy, which syncs providers and access info into them | Many computers and apps; change once, apply everywhere |
| System settings | Public Base URL, reverse-proxy domain, advanced query, backup, theme and more | Reverse proxy, backup and migration |

hapiy gives Agent apps one unified entry point, and keeps provider rotation, failover, troubleshooting, rewriting, managed configs and usage accounting in one place.
