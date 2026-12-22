# Security

pneu renders mail from anyone in a browser that is also signed in to
everything else, so a hole in it matters. If you find one, please tell me
privately first.

## Reporting

Use GitHub's private vulnerability reporting: on this repository, **Security →
Advisories → Report a vulnerability**
([direct link](https://github.com/jmckible/pneu/security/advisories/new)).
Please don't open a public issue for it.

Say what you tested (the commit, from `pneu version`), what an attacker has to
control, and what they get. A message that shows it is the most useful thing
you can send: a whole HTML document, in the form of the cases in
[testdata/hostile](testdata/hostile/README.md). Use made-up addresses and
hosts, never real mail.

I'll confirm I have it, fix it on `main`, and credit you in the fix unless
you'd rather not be named. Only `main` is supported: `pneu update` is how an
install gets a fix.

## What counts

Anything that lets a message, a web page in another tab, or a machine that
isn't paired do something the owner didn't ask for. For example:

- a message that runs script, reaches the app's own routes, or loads anything
  the mail frame's policy doesn't name (AGENTS.md, "Code rules");
- a remote image fetch that reaches a host it shouldn't, or tells a sender
  more than docs/trackers.md says it does;
- a request from another origin, or from an unpaired client or phone, that
  the server acts on;
- a token, a push subscription, or mail content reaching a log, a prompt, or
  a page it doesn't belong on.

Someone already running as your user on the machine is outside what pneu
defends against.
