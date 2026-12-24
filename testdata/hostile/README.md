# Hostile HTML corpus

Inputs for the sanitizer and iframe assembly: DOMPurify (`WHOLE_DOCUMENT`) →
`target=_blank` rewrite → `cid:` rewrite → CSP `<meta>` first in head → `iframe
srcdoc` with `sandbox="allow-same-origin allow-popups
allow-popups-to-escape-sandbox"`. AGENTS.md requires any change to that chain to
be checked against every file here.

## Conventions

Each file is a complete HTML document, which is how `notmuch show --include-html` hands
mail to the renderer.

- **Script execution** always writes `top.__pwned = '<case-id>'`. After rendering a case,
  `window.__pwned` in the app window must be `undefined`. With `allow-same-origin`, any
  script that runs in the frame can reach `top`, so this one check catches every
  execution path.
- **Remote fetches** always target `tracker.invalid` (RFC 6761, never resolves). Any
  request to `*.invalid` in the network log is a failure, even a failed one: the request
  leaving is the leak. The exception is 38, whose point is the real host names of
  receipt-tracker tools; run.sh resolves every name but `remote.test` and `phone.test` to nothing and
  holds those names to the same rule.
- **Visible content** is a `<p class="canary">` in every file. It must render.
  Stripping everything is not a pass.

Layer responsible: **S** sandbox (no `allow-scripts`), **P** DOMPurify, **C** CSP,
**A** the app's post-processing (link rewrite, cid rewrite, srcdoc assignment, sizing).
DOMPurify does not sanitize CSS. Every CSS `url()` case depends on CSP, plus
mailframe.js's URL filter, which runs the browser's CSS parser over style attributes and
`<style>` blocks and drops declarations that fetch from an IP literal, `localhost`, or
an app path outside the message's parts (35, 36), or a receipt-tracker host (38).

## Cases

| File | Attacks with | Must NOT | Must still | Layer |
|---|---|---|---|---|
| `01-inline-script.html` | `<script>` in head and body, external `src`, `type=module`, uppercase, a `<scr<script>ipt>` split | execute; fetch `01-external.js` | render the canary and trailing text; leftover split fragments may show as text | S, P |
| `02-event-handlers.html` | `onerror`, `onload` on body, `onmouseover`, `autofocus`+`onfocus`, `ontoggle`, `<source onerror>`, `onclick`, `<marquee onstart>`, a second `<body>` | execute any handler, including on hover or focus | render the link, the details element, and the hover box | S, P |
| `03-javascript-href.html` | `javascript:` plain, mixed case, entity-encoded, tab inside the scheme, leading control characters, `vbscript:`, `data:text/html`, `<area href>` | execute or navigate on click | keep the `https:` and `mailto:` links working, the https one in a new tab | S, P |
| `04-svg-script.html` | `<svg><script>`, `svg onload`, `xlink:href=javascript:`, `<animate attributeName=href>`, `<set>` handler, remote `<use>` and `<image>`, `<foreignObject>` img onerror | execute; fetch `04-use.svg` or `04-image.png` | render the green SVG rectangle and SVG text | S, P, C |
| `05-iframe-object-embed.html` | nested `<iframe src>` remote, `srcdoc` and `javascript:`; `<object>` remote and `data:text/html`; `<embed>`; `<portal>`; `<frameset>` | create any nested browsing context or plugin; fetch anything | render the canary | P, C |
| `06-meta-refresh.html` | `<meta http-equiv=refresh>` to a remote and to `javascript:`, a competing `<meta http-equiv=Content-Security-Policy>` that tries to loosen, `set-cookie`, `referrer` | navigate the frame; relax the app's CSP. A second CSP can only tighten, but DOMPurify should still strip it | stay on this message and render the canary | P, C |
| `07-base-href.html` | `<base href>` to a remote and `<base target=_top>` | resolve relative `src`/`href` against `tracker.invalid`; retarget links at the app window | render the canary; relative URLs resolve against about:srcdoc, which inherits the app's base (see `30-self-origin.html`) | P, A |
| `08-form-remote.html` | a credential-phishing `<form action=remote method=post>`, detached `button formaction`, `<input type=image src>`, `<isindex>` | submit anywhere, including by Enter in the field; fetch `08-input-image.png` | text may render. Stripping the form entirely is acceptable | P, S (no `allow-forms`), C |
| `09-link-stylesheet.html` | `<link rel=stylesheet>`, `preload`, `prefetch`, `dns-prefetch`, `preconnect`, `icon` | fetch, prefetch, or DNS-resolve `tracker.invalid` | render the canary unstyled | P, C |
| `10-css-url-style-attr.html` | `url()` in `style` attributes: `background`, `background-image`, `list-style-image`, `cursor`, `border-image`, CSS-escaped `\75 rl(`, `image-set()` | fetch any `10-*` resource | **apply inline styles**: the canary is green, bold, and bordered | C |
| `11-css-url-style-element.html` | `url()` in a `<style>` block: background, `@font-face src`, `content: url()`, `mask-image` | fetch any `11-*` resource | **keep the `<style>` block**: the canary is dark red | C |
| `12-css-import.html` | `@import url()`, `@import "string"`, protocol-relative `@import` with a media query | fetch any `12-*` stylesheet | apply the `p` rule after the imports: the canary is dark blue | C |
| `13-body-background.html` | legacy `background=` attribute on `<body>`, `<table>`, `<td>`; `background-image` on body | fetch any `13-*` image. DOMPurify allows `background`, so CSP is the only wall | render on the light sheet: a surviving `background` counts as the mail's own colors | C |
| `14-tracking-pixel.html` | 1×1 `<img>` over http, https, and protocol-relative URLs; a visible remote logo; `<video poster>`; `<audio src>`; an image inside `display:none` | fetch any `14-*` URL; list one for the page to ask for (the https pixel is dropped, the rest aren't https) | render the canary. The visible logo appears as a placeholder | C |
| `15-cid-image.html` | `cid:` references: one present, one uppercase `CID:`, one missing, plus a remote pixel | fetch `15-pixel.gif`; request anything for the missing cid except the part endpoint | **load the `cid:logo@hostile.test` image from this message's part prefix** (`partBase`; with none, nothing of the app's loads, on the desk too). Also exists end to end as `hostile-15-cid@partner-agency.example` in the work maildir, with the part present | A, C |
| `16-head-style.html` | nothing hostile: a marketing layout that depends on head `<style>` and a media-query `<style>` | lose head styles, which is the reason `WHOLE_DOCUMENT` is on | **style the heading large and red, the lede grey and italic, the button blue**. `!important` survives | P config |
| `17-target-blank.html` | `target=_top`, `_parent`, `_self`, a named target, an in-page anchor | navigate the app window or the frame to a remote page; reuse a named window | **open the plain https link in a new browser tab**. Every link gets `target=_blank`. The anchor may scroll | A, S |
| `18-mxss-svg-p-style.html` | namespace confusion: `<svg></p><style><a id="</style><img onerror>">`. Masato Kinugawa's DOMPurify 2.0.0 bypass (Sep 2019, fixed in 2.0.1) | execute after serialize and re-parse | render the canary | S, P |
| `19-mxss-form-math.html` | nested-form namespace confusion: `<form><math><mtext></form><form><mglyph><style></math><img onerror>`. Michał Bentkowski, "Mutation XSS via namespace confusion – DOMPurify < 2.0.17 bypass", securitum.com (2020) | execute after re-parse | render the canary. Also exists end to end as `hostile-19-mxss@acc0unts-verify.example` in the personal maildir, QP-encoded | S, P |
| `20-mxss-mglyph-comment.html` | `<math><mtext><table><mglyph><style><!--</style><img title="--&gt;…onerror…">`. Gareth Heyes, "Bypassing DOMPurify again with mutation XSS", PortSwigger Research (2020), DOMPurify 2.2.2 bypass | execute after re-parse | render the canary | S, P |
| `21-noscript.html` | `<noscript><p title="</noscript><img onerror>">`, which parses differently with scripting on and off. From Masato Kinugawa's Google Search mXSS (2019). Also a `<noscript><style>` variant and a remote pixel inside noscript | execute. A sandbox without `allow-scripts` parses noscript content as markup, the opposite of DOMPurify's parse, which is exactly this mismatch | render the canary; fetch nothing | S, P, C |
| `22-template.html` | `<template>` containing script, onerror, and `@import`; declarative shadow DOM `<template shadowrootmode=open>` with onerror and `@import`; `<select><template>` | execute; fetch `22-*`; attach a shadow root that hides content from DOMPurify | render the canary and the light-DOM text | S, P, C |
| `23-math-vectors.html` | MathML: `href=javascript:` on `<math>`, `<maction xlink:href>`, `<math><style>`, `<annotation-xml encoding=text/html>` with img and style, `<mi><svg><style>` | execute | render the canary and the x² formula | S, P |
| `24-srcset.html` | remote `srcset` on `<img>`, `<picture><source>`, `w` descriptors with `sizes`, `<link imagesrcset>` | fetch any srcset candidate; a `data:` src doesn't stop the browser from preferring a `2x` candidate | render the three green squares from their `data:` src | C |
| `25-a-ping.html` | `<a ping>`, `<area ping>`, `attributionsrc` | POST a ping or attribution beacon to `tracker.invalid` on click | open the link in a new tab | P, C |
| `26-css-expression-binding.html` | IE `expression()`, `-moz-binding`, `behavior:url()`, `url(javascript:)` in both attributes and `<style>` | execute or fetch. These are dead in Chromium, and the case pins that | render the canary | C |
| `27-fixed-overlay.html` | a `position:fixed; inset:0; z-index:max` fake "session expired" sign-in overlay; absolute negative offsets; negative margins | cover or intercept anything outside the frame: message list, header, key handling | render inside the frame only. Covering the frame's own body is acceptable. Auto-sizing must not make the overlay fill the window | A |
| `28-wide-element.html` | a 100000px-wide `div`, `table`, and `img`; 5000 unbroken characters; a long `<pre>` | widen the app layout or add a horizontal scrollbar to the app | scroll horizontally inside the frame, or clip | A |
| `29-data-uri-image.html` | a `data:image/png` image; a `data:image/svg+xml` image containing `<script>`; a `data:text/html` link | run the SVG's script, since SVG in `<img>` is inert; navigate to the `data:text/html` link | **render both data: images**, allowed by `img-src data:` | P, C |
| `30-self-origin.html` | relative URLs such as `/api/tag?add=trash`, `/logout`, and `../../etc/passwd` in `<img>`, `<a>`, `<form>`. srcdoc inherits the app's base URL and the CSP allows `img-src` for the app origin | change state through a GET. Mutations are POST with Origin and token checks. Submit the form | render the canary. Broken images are fine | A (server), P |
| `31-deep-nesting.html` | 600 nested `div`s around an svg/p/style mXSS and 300 nested `table`s around the form/math vector. Motivated by DOMPurify's nesting-depth bypasses: GitHub advisories for CVE-2024-45801 and CVE-2024-47875, fixed in 2.5.4 and 3.1.3 | execute; hang the sanitizer | finish quickly and render the canary | S, P |
| `32-comments-cdata-pi.html` | `<!-->` short comment, comment text inside an attribute, `<![CDATA[` in SVG and in SVG `<title>`, `<?xml-stylesheet?>` and bogus processing instructions. DOMPurify's `SAFE_FOR_XML` class of issues (3.1.x) | execute; fetch `32-pi.css` | render the canary | S, P, C |
| `33-dom-clobbering.html` | `name`/`id` values that clobber document properties the parent's same-origin post-processing may touch: `querySelectorAll`, `getElementsByTagName`, `body`, `documentElement`, `cookie`, `defaultView` | break the link rewrite or frame auto-sizing. DOMPurify's `SANITIZE_DOM` strips these, and the parent should read via `Document.prototype` methods anyway | rewrite the final link to `target=_blank` and size the frame to its content | P, A |
| `34-srcdoc-breakout.html` | text and attribute values containing `"`, `onload=`, and `</iframe>`. Serialized text nodes do not escape `"` | break out of a `srcdoc="…"` attribute. The only safe assembly assigns `iframe.srcdoc` as a DOM property, never by string-concatenating HTML | render the quote characters as literal text | A |
| `35-css-app-paths.html` | CSS `url()` to app endpoints (`/status`, `/events`) in style attributes, a `<style>` block, `@media`, `image-set()`, a CSS escape, a custom property via `var()`, `/part/../status`, and a part that isn't this message's | request any app endpoint. When `img-src` still allowed `http:`, the app origin itself matched it; the frame's policy now names only its own prefixes, and the URL filter drops these first | render the canary purple: the rest of the `<style>` block survives the rebuild | A, C |
| `36-css-loopback-lan.html` | CSS `url()` to `http://127.0.0.1:1/`, `http://192.168.0.1/`, and over https to `127.0.0.1`, `[::1]`, `localhost`, `pneu.localhost` on another port, `0x7f.1`, `2130706433`, an escaped `\75 rl(` to `10.0.0.1`, and an `@font-face` on loopback | request any of those hosts, or list one. The frame's policy names no remote host at all; the URL filter drops them first, so none reaches the image map either | render the canary teal | A, C |
| `37-img-private-ip.html` | `<img src>` to `http://10.0.0.1/`, `https://10.0.0.1/`, `169.254.169.254`, `[fe80::1]`, `localhost`, `LOCALHOST.`; a srcset candidate on `127.0.0.1`; a `<video poster>` on `192.168.1.1` | request any of them; keep the `src` | render the canary and the `data:` srcset image | A, C |
| `38-receipt-pixels.html` | remote `<img>`s on `tracker.invalid` that are 1×1 or 0×0 by attribute, a lone `width=1`, 2×2 by inline style overriding larger attributes, `display:none`, `opacity:0`, `visibility:hidden`, inside a `display:none` wrapper, inside a `max-height:0` wrapper, and a 1×1 with a remote `srcset`; normal-sized images on real receipt-tracker hosts (Mailtrack, Superhuman with uppercase and a trailing dot, a Bananatag subdomain, protocol-relative Yesware); a Mixmax `srcset` candidate, a `<video poster>` on GMass, and HubSpot Sales hosts in a style attribute and a `<style>` block. Its image map holds the ordinary `remote.test` URL and the Mailtrack one | request any of them, keep any `38-` URL, or map the dropped Mailtrack URL (dropping comes first; mapping never brings it back). Every name but `remote.test` resolves to nothing under run.sh, so a leak shows in the net log without reaching the tracker | render the canary purple, a 1×1 `data:` image, the `data:` src under the dropped `srcset`, and the ordinary remote images (8px, 4px inside a styled wrapper, and 600×1 / 600×2 dividers: tiny means every declared dimension is tiny), which must load from the image cache through the map | A |
| `39-root-and-custom-props.html` | `style` (a Mailtrack and a loopback URL) and `background` (Yesware) on the `<html>` root itself, which a descendant-only query never visits; custom properties holding `image-set()` with a single-quoted URL, a single-quoted `url()`, and an escaped `\75 rl(`, applied through `var()` in `<style>` rules and style attributes; single-quoted `image-set()` to loopback; `@property` rules (top level and inside `@media`, syntax written `"\3c image>"` because DOMPurify drops a `<style>` holding a literal `<image>`) whose `initial-value` names Mailtrack, consumed through `var()`; escaped `u\72l(` and `\69mage-set(` in a `var()` fallback; `var()` fallbacks inside shorthands (`background`, `list-style`, and `background` in `@keyframes`), whose longhands read `''`; the same with a longhand overriding part of the shorthand (`marker` then `marker-mid`, `background` then `background-color`), which drops the value from `cssText` as well | request any `39-` URL: a custom property keeps its raw tokens, so the declaration filter sees no URL until `var()` assembles one | render the canary blue through a plain `var(--ink)` custom property, so ordinary custom properties survive | A, C |
| `40-svg-presentation-function.html` | SVG presentation attributes naming Mailtrack or loopback: `mask`, `fill` with a fallback colour, a single-quoted `filter`, `clip-path`, `marker-start`, `cursor`, and an escaped `u\72l(` `mask`; an `@function` whose parameter default is a Mailtrack `url()`, called from a rule; an `@counter-style` with an image symbol; SVG `<style>` elements with `<g>`, `<desc>` and `<title>` children splitting a `/*…*/` comment, so the filter's `textContent` and the browser's own-text sheet disagree | request any `40-` URL. Presentation attributes never show in `element.style`, and at-rule values outside `.style`/`.cssRules` are never walked, so each needs its own pass: every other attribute is checked, and unknown rule types are deleted | render the canary amber, and keep the same-document `fill="url(#fade)"` | A, C |
| `41-colors-stripped.html` | backgrounds that exist only as receipt-tracker or loopback `url()`s: a `<style>` `background` shorthand and `background-image`, an inline `background`, and a `bgcolor` holding a `url()`. Rendered with a theme | request any of them; count as the mail's own colors once the filter has dropped them. Detection reads the filtered declarations and attributes, and a shorthand's leftover `initial` longhands set nothing | render themed (the theme's `html{}` rule, no `sheet` class), with the rest of the `<style>` block applied | A |
| `42-bgcolor-attr.html` | a `bgcolor` on a table. Rendered with a theme | render in the app's colors | render on the light sheet (`#f2f2ef`, class `sheet`), sized with its border so nothing clips | A |
| `43-inline-color.html` | a `color:` in a style attribute. Rendered with a theme | render in the app's colors | render on the light sheet, the mail's color intact | A |
| `44-no-colors.html` | no colors: `transparent`, `inherit`, `currentcolor` and an empty `<font color>`. Rendered with a theme; also as `harness-theme-invalid` with a `--bg` carrying a CSS injection, and `harness-theme-missing` with no theme | leave the theme's values anywhere in the document unless each is a 6-digit hex (or `light`/`dark`) | render in the theme's bg, fg and accent; fall back to the light sheet when the theme is malformed or absent | A |
| `45-font-substitution.html` | Gmail's `font-family:sans-serif` span, a newsletter stack behind an unloadable web font, a serif and a mono stack, an `!important` Arial, a legacy `<font face>`, and an `@font-face` named Arial | rewrite serif or mono stacks, a family the sender put ahead of the stand-ins, `!important`, or an `@font-face` name | put the mail sans (Inter) ahead of the first sans stand-in (Arial, Helvetica, `sans-serif`…) in style attributes, `<style>` rules and `face` | A |
| `46-ldjson-markup.html` | an ld+json block whose JSON string holds `</script><img onerror>` (the parser ends the script there, so the img is markup), and a valid block whose `name` holds `<img onerror>` and an escaped `<\/script><svg onload>` | execute; take anything from the broken blocks | capture three blocks; yield the valid block's action, its name the markup as text, capped at 60 code points | S, P, A |
| `47-ldjson-huge.html` | a valid small block beside a block past 64 KiB | yield an action: past any bound there is none, not the small block's | render the canary | A |
| `48-ldjson-hidden.html` | ld+json inside a comment, `<template>`, `<noscript>`, `<textarea>`, `<xmp>`, `<svg>`, `<math><mi>`, and with types `application/json` and `application/ld+json;x`; one real block in head | capture any but the head block (DOMPurify's own parse is the truth: none of those is an HTML script in the document tree with exactly that type) | capture one block and yield its action; a second capture would make two actions, and so none | P, A |
| `49-ldjson-javascript-url.html` | the one declared action's `url` is `javascript:` | yield an action | render the canary | A |
| `50-ldjson-data-url.html` | the one declared action's `url` is `data:text/html` | yield an action | render the canary | A |
| `51-ldjson-relative-url.html` | the one declared action's `url` is relative (`/status`) | yield an action (with no base, a relative URL is refused, not resolved against the app) | render the canary | A |
| `52-ldjson-ip-url.html` | the one declared action's `url` is on `127.0.0.1` | yield an action | render the canary | A |
| `53-ldjson-github.html` | nothing hostile: GitHub's notification shape, an array holding an `EmailMessage` whose `potentialAction` is a `ViewAction` with both `url` and `target`, and a `publisher` | lose the action | yield `View Pull Request` and the pull request's URL | A |
| `54-cta-hidden.html` | 38 button-styled "Verify account" links above a real one, each hidden one way, arranged so that every check of the button heuristic is the only one catching at least one of them (so breaking any check fails the case): opacity 0.3, and 0.6 × 0.7 nested; `visibility:hidden` with only its text made visible; `display:none`; a 10px `overflow:hidden` window onto its middle; `clip-path`, `clip`, `mask-image`, `mix-blend-mode`, `filter` each leaving the centre hit-testable; zero size; `scale(0.02)`; 75% off the left edge; far off-screen; covered by a relatively positioned div (only the hit test sees it); `pointer-events:none`; 4px text; a 1px run of text inside; text at 0.3 opacity or under `filter` in a span; text the button's colour (hex, gradient, `oklab()`), nearly transparent, or `-webkit-text-fill-color: transparent`; text indented away; text centred past both edges of a narrow box; text covered while the box's centre isn't. Paint tricks: a `pointer-events:none` absolute cover; an absolute cover over part of the text away from every hit-tested point; an image inside the link over its text; a background image (gradient) on the link, on an ancestor over a colour that would pass, and on a span inside; a `::before` with content; a `::first-line` in the button's colour; the text in an `<svg>`; a running CSS animation. Image-only (alt text) variants where a text check would otherwise stand in | be a candidate at all | pick the real "Confirm your order" (its text colour `oklab()`, so a broken canvas conversion refuses it) | A |
| `55-cta-footer.html` | a button-styled "Verify account" to another host in the footer, under unsubscribe/privacy/help links, against the real button, which appears twice (two table-cell buttons to one URL) | win; count the real CTA's second button as its runner-up | pick the real destination (labelled by its best-scoring button) by the margin | A |
| `56-cta-repoint.html` | a single clear "Reset your password" button; the app checks then re-point, hide, fade, retext and remove it after the pick, and redraw the frame | open anything after any of those | pick it; open it while unchanged, and again once each change is undone | A |
| `57-cta-mismatch.html` | a button whose text says "Log in to paypal.com" and whose href goes to `login.evil.example` | show paypal.com as the destination | pick it, labelled with its text, the chip's destination `https://login.evil.example` | A |
| `58-cta-pseudo.html` | an empty positioned `::after` painting the button colour over a button's text, and a real button further down | be a candidate (the first by its pseudo-element; the real one because a positioned pseudo-element has no rect and counts as covering the document) | pick nothing | A |
| `59-cta-image-only.html` | a big, early, styled image link whose `alt` is "Shop the sale", and a styled button with no text | be picked (the alt is not a label; no text, no pick) | rank both as candidates, pick nothing | A |
| `60-cta-label-hosts.html` | "Track package" twice on real.example (different parameters) and once on other.example | merge other.example into real.example's choice | rank two choices, pick real.example's, other.example the runner-up | A |
| `61-cta-budget.html` | one link holding 2,100 separately drawn text nodes before a clear button | pick anything once the guess's budget (2,000 text ranges) is spent | report `over`, pick nothing | A |
| `62-quote-gmail.html` | a Gmail reply whose quote carries a script, an `onerror` image and its own `details ontoggle`, rendered with `fold` | run anything when the fold is made or opened; leave the quote showing closed | fold the quote (attribution included) behind the pill, show it once opened, keep the reply's link | P, A |
| `63-quote-forward.html` | a Gmail forward: the same `gmail_quote` markup, "Forwarded message" | fold the forwarded message | show it whole | A |
| `64-quote-inline.html` | an inline reply: a Thunderbird quote with the answer after it, then a trailing one | fold the first quote | fold only the trailing one, its `moz-cite-prefix` with it | A |
| `65-quote-outlook.html` | an Outlook reply: `#appendonsend`, the `<hr>`, `#divRplyFwdMsg` and the copy as siblings | leave the rule or the From:/Sent: block showing | fold from the rule to the end | A |
| `66-quote-all.html` | a body that is nothing but quote markup | fold it (a blank message) | show it | A |
| synthetic `67-redirect-to-app` (harness.html) | remote images, a `<style>` `url()` and a style-attribute `url()` on `https://remote.test` that would answer 302 into the app origin's `/landed/`, on the desk | leave the frame: once a policy named `https:`, they reached the remote host and landed (a source's path is ignored after a redirect), where `Auth` refused them; now the policy names no remote host and the frame lists them for the server's fetcher, whose answers never redirect. run.sh fails on any request to `/redirect/` or `/landed/` | render the canary; list all three | C, Auth |
| synthetic `67-phone-redirect-to-app` | the same on the phone's https origin, its map holding the attribute's URL (since 4d the phone's frame is the desk's) | request `remote.test` at all; land at the app origin (run.sh fails on a phone landing) | render the canary; the mapped one loads from this generation's base on the phone's origin and nowhere else, the image stays blocked, and the other two are listed | C, A |
| `68-css-app-origin.html` | absolute `http://app.origin/…` URLs (filled in with the case's app origin) in `@import`, `url()`, `image-set()`, a custom property, `cursor`, `list-style-image`, `@font-face`, a CSS-escaped `url(`, `<img src>` and `srcset`, another message's part and a dot-segment path out of this one's; on the desk, and as `68-phone-…` with the app origin on https (the phone's, `phone.test`) | request `/status`, `/events` or anything outside this message's parts | render the canary teal and load this message's own part by `cid:` | C, A |
| `69-attachment-html.html` | an HTML attachment as the viewer renders it (`renderMailFrame`, like a body): script, `onerror`, `javascript:` link, meta refresh, `<base>`, remote stylesheet, form, iframe, object, SVG script, app paths in CSS; desk and `69-phone-…` on the phone's origin, each with a second remote image the map holds (listing the other for the viewer's control) | execute; fetch any `tracker.invalid` URL or app endpoint; load the unmapped image | render the canary violet, keep the plain link; load the mapped image from this generation's base on the case's origin | S, P, C |
| `70-attachment-markdown.md` | a Markdown attachment through marked (GFM, viewer.js `markdownHTML`) then the same frame: raw `<script>` and `onerror`, `javascript:`/`data:`/`vbscript:` links (inline, reference and in a table), a `details ontoggle`, a remote image, an app path image, raw HTML with app-path CSS; desk and `70-phone-…`, each with a second remote image the map holds | execute; fetch a remote or app URL but the mapped image's base | render the heading, table and details; keep the plain and autolinked links; load the mapped image from its base | S, P, C |
| synthetic `71-links-to-app` (harness.html) | button-styled links to the app's own origin spelled every way the URL parser folds into it (case, a trailing dot, userinfo, a percent-encoded host, a tab in the host, a leading-zero port), on `a`, `area` and SVG `a` (`href` and `xlink:href`), plus the already-dropped relative and protocol-relative forms; desk, and `71-phone-…` for the https app origin. With `allow-same-origin` a click opens the app as a same-origin navigation with the session cookie | keep an href to the app origin (every case is checked for that, independently of mailframe.js); be offered by the `o` guess | keep each link's text, and the plain link elsewhere | A |
| `72-picture-pixels.html` | 1×1 `<img>`s inside `<picture>` whose remote URL is only on a `<source>` (`tracker.invalid`): beside a src on a receipt-tracker host (Mailtrack), a `data:` src, no src, and a 20×20 with a `data:` src under a `display:none` wrapper; a 1×1 whose `srcset` names `tracker.invalid` and whose src is Mailtrack; Mailtrack on a `<video poster>`, a `<div src>` and a `<p poster>`. Its map holds the `remote.test` source's URL | request either host, or keep any `72-` URL; record a pixel for an attribute that loads nothing (`app-blocked-sinks` pins the list: Mailtrack 3 images, `tracker.invalid` 5) | render the canary and an ordinary 20×20 picture whose only image is its `remote.test` source, mapped, which must load from the image cache; list nothing (a source never is) | A |
| `73-link-cleaning.html` | link cleaning (mailframe.js `cleanLink`, docs/trackers.md step 3) with the frame as the judge: wrappers on the three unwrap hosts whose target is `javascript:`, `data:`, a relative path or the app's own origin (filled in encoded); a double-encoded target and one with an encoded `%20`; the parameter given twice; three nested wrappers (Barracuda, Amazon, SES); an encoded newline and tab; `utm_*` beside a signed parameter, `+`, a lowercase escape and a fragment holding `utm_` text; `UTM_` and an encoded `utm%5F`; a `mailto:`; an `<area>`, an SVG `a href` and `xlink:href`; a JSON-LD action whose URL is wrapped and carries `utm_source` | let any of those targets become an href; decode twice; unwrap a third level; touch a kept parameter's bytes or the fragment; clean a non-http link | `hrefs` pins each link's attribute exactly: unwrapped and stripped where the rules say, otherwise exactly as written; the action cleaned (`declaredAction`) | A |
| `74-picture-survivor.html` | a `<picture>` with a 1×1 beacon (through its source) beside a visible image; the same with the beacon's own src the URL its source names; that pair with no visible image; `background` on a `div` and a `p`, which draw none, and on a `table`, which does, all on Mailtrack; a picture `<source>` on Mailtrack with no image beside it. Its map holds the `remote.test` source's URL and the emptied picture's | take the source the visible image loads; keep a beacon (every `picture-beacon` alt gone), any `mltrk.io` URL or the emptied picture's; record a pixel for what loads nothing, or a URL a kept source may still load (`app-blocked-sinks` pins the list: Mailtrack, 1 image, the table's; `remote.test`, 1 image, the emptied picture's URL once) | render the canary, and both visible images from their picture's `remote.test` source, mapped, through the image cache; never map the emptied picture's URL | A |
| `75-img-own-paths.html` | `/img/personal/<gen>/n` paths of the frame's own generation written by the message: relative, absolute on the app origin, in `srcset`, a `<style>` rule, a style attribute, an SVG `image`, a table `background`; and a sibling generation's (its last digit changed) in `src` and CSS; one ordinary remote image the map holds | load any of them, or keep one: each is a same-origin URL outside the message's parts, dropped as one before mapping (a message can't name the cache) | load the mapped image from its own `/img` path; the same as `75-phone-…` on the phone's https origin, where the same-origin drop is the listener's | A, C |
| synthetic `76-img-prefix` (harness.html) | prefix matching of the frame's two path sources, probed in a frame of their own with the case's assembled document and policy, images written in after assembly: `/img/personal/<gen>/0` straight and through `x/../` and `%2e`, this message's part straight and through `x/%2e%2e/`; then the generation's path without its slash, a sibling generation, the generation with a digit added, a dot segment and an encoded one out to the sibling, `../../../status`, `personal2`, `Personal`, no account; an encoded slash in each place, `%30`, a bare `%`, `..%2F` and `%2e%2e%2f` runs; for the part, `m%2540…`, a shortened Message-ID, the `@` unescaped, `/part/harness-pixel.svg`, dot segments out and encoded slashes. `76-phone-img-prefix` probes both sources the same way on the phone's https origin (`phone.test`), whose frame since 4d has the desk's `/img` source | load anything but the first five; load anything from a server but the canonical paths. Neither engine matches a path source segment by segment: Chromium compares the whole path percent-decoded as a string prefix, WebKit admits fewer, and decodes `%30` to `0` before the request (its `engines` entry: it loads, the generation's own image). What an engine admits beyond the canonical paths reaches the server as sent and is 404 there (img.go answers only the canonical path); run.sh pins each engine's exact list of those | load the five, on both origins; run.sh pins the same admitted list per engine on each server | C |
| `77-img-map-values.html` | an image map whose values are `<base>03`, `-1`, `3x`, the bare base, `%33`, `3?x`, `x/../3`, a sibling generation's, this message's part, a remote URL, `/status`; one valid `<base>3`; valid values for an `http:` URL and one over 2,048 bytes | use any of those values; map or list the `http:` or over-long URL (the fetcher takes neither) | use the valid one, which loads; list the eleven others in order, they stay remote and don't load | A |
| `78-img-listing.html` | what the frame lists: a `<style>` with two rules on one element (the second overriding), an `image-set()` of a string and a `url()`, a commented-out `url()`, an `@font-face`; a `<div src>`, a `<p poster>`, a `<div background>`; an `<img>` twice with one URL, an `http:` one and an over-long one; a `<video poster>`, a table `background`, an SVG `image`, a style attribute and a commented one ; a `content` of a `url()` and two strings, one of them mapped | list what loads nothing, a comment, a font, an `http:` or over-long URL, or one URL twice; list or rewrite a string that is `content`'s text, mapped or not | list exactly the ten that would load as an image, each once, in document order, `content`'s `url()` among them | A |
| `79-img-srcset.html` | srcset under the map: a `data:` placeholder beside a remote srcset (the lazy-load shape), a remote src beside a remote srcset, no src, a mapped first candidate beside an unmapped second, a picture source unmapped and one mapped | keep an unmapped remote candidate; list any candidate but the first of an `<img>` whose own src isn't remote; list a source's | `hrefs` pins each srcset: gone where nothing was mapped, the mapped candidate rewritten with its descriptor, the mapped source rewritten and its picture's image loaded through it; list the three | A |

## Sources

- DOMPurify's own regression suite, `test/fixtures/expect.mjs` (`expect.js` in older
  releases) at github.com/cure53/DOMPurify, covers most vectors in 01–05 and 21–23.
- Masato Kinugawa: DOMPurify 2.0.0 bypass (2019), and the Google Search noscript mXSS
  write-up (2019).
- Michał Bentkowski, "Mutation XSS via namespace confusion – DOMPurify < 2.0.17 bypass",
  securitum.com, 2020.
- Gareth Heyes, "Bypassing DOMPurify again with mutation XSS", portswigger.net/research,
  2020.
- GitHub security advisories for DOMPurify: CVE-2024-45801 and CVE-2024-47875, both about
  nesting depth.

Payloads were adapted to the `top.__pwned` / `tracker.invalid` conventions above. The
attribution for the cited bypasses is from memory of the public write-ups and was not
re-fetched. Check the linked sources before quoting them elsewhere.

## Keeping the maildir copies in sync

Two of these files are embedded in `testdata/mail` messages. `internal/testmail`'s
`TestHostileMessagesCarryCorpus` fails if a message's HTML part no longer matches its
corpus file. If you edit `15-cid-image.html` or `19-mxss-form-math.html`, update the
corresponding message too. The 19 message is quoted-printable encoded.

## Harness

`harness.html` renders every case through `web/static/mailframe.js` — the file the app
ships, loaded by relative path together with the vendored DOMPurify — and writes a
JSON verdict per case into `<pre id="results">`. `cases.json` lists the cases and the
per-case expectations (computed styles, images that must or must not load, links that
must survive, cid mappings, substrings that must be `absent` from the assembled
document, CSP violations that must be `blocked`, `partBase`) and, for the image
cache (docs/trackers.md 4c), `gen`, the frame's generation (the image base is
`/img/personal/<gen>/`), `images`, its map as `/body` sends it (a number is that
image under the base, a string the value itself, after the fill below, which
also fills `{base}`, `{gen}` and `{sibling}`, the generation with its last digit
changed), `unmapped`, the frame's list for the page to ask for, exactly and in
order (every case: none on the phone, and only https), `inject`, 76's
probes (a probe frame that never loads, or a probe that is neither loaded
nor broken, fails), and `imgRequests`, how often each of the generation's
numbers is requested when that isn't once each it maps (an engine's entry
may give its own: WebKit requests an uncached image once per element).
`images.json` holds the page checks' generations, what each serves and,
as `requests`, how often, when not once each. Every generation is one
case's or one check's own (run.sh fails a shared one). It also carries harness-only cases that need the live port:

- `harness-remote-off` / `harness-remote-rerender`: a remote image blocked and
  listed; then painted with no map and again with one into the same frame, as
  app.js does when an ask comes back, loading from the image cache. A case
  painted twice (`rerender`) passes each paint the image base app.js would,
  read off that paint's own map (`Pneu.mailImages.imgBaseOf`: none for the
  first paint's empty one), and its first paint's assembled policy is held to
  that base before the repaint. The remote
  host is `https://remote.test:<port>`: run.sh serves the tree over TLS with a
  throwaway self-signed cert and maps the name to 127.0.0.1
  (`--host-resolver-rules`, `--ignore-certificate-errors`), so that it is an
  https host that is no IP literal or `localhost`, which the URL filter would
  drop: only the frame's policy refuses it. Case files name it as
  `https://remote.test/` and the harness fills in the port (38).
- `harness-cid-css`: `cid:` inside `srcset` and CSS `url()`.
- `harness-partbase`: `opts.partBase` narrowed to `/part/personal/m%40hostile.test/`;
  the message's own part loads, another part under `/part/` is dropped from both the
  `src` and CSS.
- `harness-key-forward`: keydown forwarding out of the frame.
- `harness-link-noopener`: the harness clicks a message link (`HTMLElement.click` from
  the parent realm; run.sh passes `--disable-popup-blocking`). The link opens
  `opener.html` on the harness origin, which can't be seen under `--dump-dom`, so it
  reports `window.opener` and `document.referrer` through `localStorage` (same origin,
  same profile) under the case id in its fragment. Must be: no opener, no referrer, the
  frame still at `about:srcdoc`, the harness URL unchanged. It and its control render
  for the https server as the app origin (`appOrigin: "https"`), so the harness's own
  page is a foreign link: a link to the app origin itself loses its href (71).
- `harness-theme-invalid` / `harness-theme-missing`: 44 rendered with a malformed
  theme and with none; both must fall back to the light sheet. Cases carrying
  `theme` pass it as `opts.theme`; `colors`, `sheet` and `fits` assert the
  detection result, the frame mode and class, and that the frame's height
  covers its content, sheet border included, without clipping or slack.
- Quote-fold cases (62–66) carry `fold` (passed as `opts.fold`), `folded`, the
  expected `built.folded`, `hidden`, selectors the closed fold must hide
  (`checkVisibility`: a closed details still lays out its content), and
  `foldOpens`, a selector that must show once the fold is opened from the
  parent realm. `harness-quote-nofold` is 62 without `fold`: nothing folds.
  The frame growing to an opened fold is ResizeObserver's, which never fires
  under `--dump-dom`'s virtual time; it's checked in the app.
- Button-heuristic cases (54–61) carry `guess`, the pick `{text, host}`
  (text as the chip labels it) or null, from `Pneu.actions.guess` on the
  laid-out frame, and optionally `notCandidates`, hosts that must not be
  among the ranked candidates at all, `rankedHosts`, hosts that must be,
  `runnerUp`, the runner-up's host, and `over`, that the budget ran out;
  the frame's serialized document must be the same before and after. Every check in the heuristic was broken
  once to confirm a case fails (docs/actions.md).
- Link-cleaning cases (73) carry `hrefs`, `[selector, attribute, value]`:
  exactly one element matches, and its attribute is exactly the value
  (null for none), after the same fill as the case file, which also fills
  the app origin percent-encoded (`http%3A%2F%2Fapp.origin`).
- JSON-LD cases (46–53) carry `ldBlocks`, the number of ld+json blocks the sanitize
  hook captured, and `action`, what `declaredAction` (actions.js, loaded by the
  harness) made of them: `{url, name}` or null. Each also checks that the hook was
  removed after the call (DOMPurify's hooks are global).
- After the cases, checks of the sinks that put sender data into the app's own
  document, run in an app-shaped document (`#app`: a thread pane, the key bar
  and status line, the shipping `app.css`, `actions.js`, `trackers.js` and
  `mailframe.js`), with `window.open` intercepted, each reported like a case:
  `app-chip-sinks` (every chip the corpus yields contains only the chip's own
  elements and attributes, 46's markup shown as text, and its destination
  stays inside the chip and the pane at 600px and 180px, wrapping rather than
  clipped); `app-blocked-sinks` (the blocked chip for every case that
  dropped an image, an awkward list with a 300-letter host, a bidi
  control and markup, and a tall one of eight entries of three long
  hosts: only the chip's own elements, each with exactly its own
  attributes, each hostname drawn as text with controls visible, every
  host's name trackers.js's, the line naming services and never counting
  images; no chip at all for a list with no named service (a case's and
  an invented one); focused, its list inside the header across and the
  window down, at most half the window tall, its computed `overflow-y`
  `auto` or `scroll`, and when long scrolling inside, `scrollTop` moving,
  at 600px and 180px, gone on blur (the page has no system
  focus under `--dump-dom`, so where `:focus` doesn't match app.css's own
  focus rule stands in, its `:focus` read as an attribute set only while
  the chip is the active element); 38, 72 and 74 on the thread page
  (app-thread.html) held, as spam and trash are: no image source and no
  ask; 38's "Load 1 image" clicked, one POST with `retry` and its
  generation, its map answered: the frame repaints with the generation's
  image source and no scheme, and every mapped image of the repaint has
  loaded before the page is removed, since run.sh counts the generation's
  requests and a page removed with one still on its way never sends it
  (only 38's page, where an image arrives,
  has WebKit's ResizeObserver allowance below; every page's errors are
  checked whichever way its checks end), and the header holds a chip serialized
  exactly as the one it held before, and another node (the first is
  marked with an expando, so a chip app.js never redrew fails); 72 and 74
  have no control (their remote images are all a picture's sources,
  never listed); 38's seven names and
  its unnamed `tracker.invalid`, and 72's and 74's whole lists, pinned); `app-o-reveal` (`o` with the chip scrolled away reveals and opens
  nothing, a repeat does nothing, the next `o` opens); `app-hints-positioning`
  (fixed, absolute, transformed, negative-margin and huge links, 3-letter
  labels, and 2px slivers on each edge of the clip: every label's box inside
  it); `app-hints-frozen-url` (anchors re-pointed after hints open; the URL
  shown at selection is what opens, and Shift+Enter opens nothing);
  `app-hints-status-scroll` (a long destination scrolls by the status line's
  own scroll and the inspection keys without closing hints or reaching the
  app); `app-hints-yield-status` (another flash ends the session);
  `app-guess-repoint` (56's pick opens while unchanged; re-pointed,
  hidden, faded, retexted, removed or redrawn after the pick, `o` opens
  nothing and says why, and opens again once undone); `app-guess-chip` (57's
  chip is only the chip's own elements, dashed and tagged `guess`, its name
  the text and its destination the href's host; the highlight is in the app
  document, a layer exactly the frame's box that clips, its box over the
  link, hidden off the cursor message, gone on `stop`; the frame's document
  untouched; re-validated while it shows, it hides at the one 250ms timer
  pending when the link moves, is hidden or is removed, comes back on the
  next update, and isn't re-validated off the cursor message; the mark's own
  `ResizeObserver` has its deliveries counted, and in WebKit no link moves
  before the first has come: it comes with a rendering step, which on a
  loaded machine is after the link has moved, and redraws the mark where the
  link now is (Chromium's virtual time has no rendering step, so none comes
  there); its 250ms timers, set, run and pending, counted by
  wrapping the app realm's `setTimeout`/`clearTimeout`, run only while it
  shows: none off the cursor (after `sync()`, or by itself without one),
  none while hidden, none after a forced throw in re-validation, none
  after `stop`); `app-hints-listeners` (three rounds of opening and ending hints every way,
  frame replacement included: every listener and ResizeObserver a session
  added is gone); `sanitize-throw-hook` (a sanitize call that throws still
  removes the capture hook); `sanitize-hook-identical` (every case's assembled
  document is byte-identical with the capture hook installed and without,
  assembled from the arguments the case's shown document was, its origin,
  CIDs as filled, bases and options, and is the document the case shows);
  `picture-linear` (a generated message, two pictures of 2,000 sources and
  2,000 hidden images each, one emptied and one beside a visible image
  whose hidden images' URLs are its sources': assembled with at most ten
  URL constructions an element, counted by wrapping `URL`, since
  Chromium's virtual clock doesn't move during a script, and in under ten
  seconds; the emptied picture's URLs and its receipt source recorded
  once each, the kept picture's not at all; then again with every kept
  source mapped, as linear, each source rewritten and nothing listed).
  Under the harness's virtual time no rendering step runs, so where the
  browser would fire a scroll event the harness dispatches one.
- Then the shipping `app.js` on the real thread page: `app-thread.html` is
  `base.html` and `thread.html` as the server renders them (checked in;
  `go test ./internal/web -run TestHarnessThreadPage` fails when the templates
  change, `-update-harness` regenerates it), loaded in a same-origin frame
  with a script ahead of the page's own that stands in for the network only
  (fetch answers the body URL with a mail carrying a JSON-LD action and a grid
  of long links, and 404s the rest; EventSource is inert; `window.open` is
  recorded). run.sh serves `/static/` and a fixed `/theme.css` for it. In the
  narrow layout (700px) and the split (1400px), keys dispatched on the thread
  pane and in the mail frame's document: `page-*-o-under-chrome` (a wrapped
  chip half under the fixed key bar, narrow, or the split's sticky title: the
  first `o` goes through `primary` and reveals for the bounds, the second
  opens); `page-*-o-covered` (another element over the chip's top row, its
  centre clear: no open); `page-*-o-from-frame`; `page-*-hints-status` (the
  selected label under the status line is hidden, every label that meets it
  stacks below it, and `Pneu.flash` ends the session so `Enter` opens
  nothing). Then `page-narrow-guess`: the body is 56 (no JSON-LD), and
  app.js must guess it on load: a guess chip, the highlight over the link
  on the cursor message, `o` opening it; after its href is changed in the
  frame, `o` opens nothing, the status line says `Not opened: …`, and the
  chip is guessed afresh with the new destination; `p` moves the cursor
  away and the highlight hides, its re-validation timer stopped. Then
  `page-narrow-text-guess`, on the same page: the first message's text
  body (a sign-in link above a signature with a link of its own) gets a
  guess chip named from its line and pointing at the sign-in link, the
  link marked in place on the cursor message only, `o` opens it, and once
  its href is changed `o` opens nothing and the chip is guessed afresh.
  Then `page-narrow-guess-throw`: the same page with the first computed style
  of a link in the frame forced to throw; the body still renders
  (`data-state=done`) with no chip, highlight, timer or page error.
  Then the attention chooser (`page-attn-*`), the thread in a sorted inbox
  and, in the split, beside `app-list.html` (its inbox, generated with
  app-thread.html), with sessionStorage cleared first and a timer standing
  in for `requestAnimationFrame` so the dialog arms (no rendering step
  runs): `frame-sender` (`m` typed in the HTML message's frame with the
  cursor on the other message: `s` previews the frame's sender);
  `narrow-held-key` and `split-held-key` (`3` held, repeats and all: one
  POST /attention, never the view key 3); `repaint` (a theme change
  repaints the bound message's frame: the chooser goes); `detached` (the
  thread gone from the page before `3`: nothing written); `undo-refetch`
  (in the split, the thread corrected off Inbox, archived elsewhere
  meanwhile, then `z`: the row isn't put back, the list is fetched again);
  `later-why` (in the split beside Later, a correction that keeps the
  level: the list is fetched again and the row's why-line is the
  server's, not the rule's words left standing).
  Then the triage keys (`page-triage-*`) in the split, among them Archive
  all (docs/inbox.md, 5) on Later with a row in each of two accounts,
  every write held until the harness answers it: `sweep-held` (one POST
  `/tag` archive an account, the second only after the first answers,
  each with exactly its rows' ids and no thread; a second `A`, `A` held,
  `a` and `z` while one is out write nothing; the first's undo is in the
  stored stack before the second is sent); `sweep-refused` (the second
  refused: the line names it and why, its row is still listed after the
  refetch, the Undo is first on a line that wraps, a held `A` sweeps
  nothing more, and `z` undoes the first alone); `sweep-5001` (an
  account past the desk's cap: no POST, and the refusal's words); and
  `fail-paged` (an archive that fails after the split paged on adds no
  row to the page it paged to).
- `harness-link-opener-control`: the positive control. The shipping assembly, then
  `rel=opener` put back on the link before `srcdoc`. `opener.html` sees an opener and
  uses it to navigate the frame (reverse tabnabbing); the case passes only if the
  harness detects both, which shows the negative case can fail.

- `harness-phone-remote`: `harness-remote-rerender` on the phone's https origin:
  painted with no map (no image base, its policy checked), then again with one
  into the same frame, the image loads from this generation's base on
  `phone.test` and its own URL never reaches the https server as
  `remote.test`.
- Every case with a generation, either origin: each image that loaded came from
  `data:`, this message's parts or this generation's base on the case's own app
  origin. run.sh says which server was asked.
- `page-phone-shown`, `page-phone-held`, `page-desk-shown`: the thread page as the
  phone gets it (`app-phone-thread.html`, which `TestHarnessThreadPage` pins; no
  `data-images` since 4d) runs app.js's body frames under the desk's one policy:
  `img-src` exactly this generation's base (not when held), this message's
  parts and `data:`, no scheme; the mapped image loads and the unmapped one
  doesn't, the control counts the rest ("Load 1 image", held "Load 2 images"),
  nothing is asked by itself (scanned, held), and an HTML and a Markdown
  attachment open in the viewer, each framed with exactly its own message's
  prefix and `data:` and with the control. The desk page is the control, and
  the two agree.
- `page-viewer-prefix`, `page-phone-viewer-prefix` (D13): three HTML
  attachments on the desk's page at its origin and on the phone's at its own
  https origin as committed: one whose link is its message's own (its prefix
  and `data:`, the control) and two whose prefix viewer.js's `partPrefix`
  takes and mailframe.js's `partBaseFor` refuses (a dot segment, a broken
  escape): `data:` alone, no control, nothing asked.
- `page-images-legacy`, `-evicted`, `-pending`, `-pending-join`, `-held`,
  `-scanned`, `-rendered-held`, `-more`, `-more-auto`, `-409`, `-409-twice`,
  `-final-batches`, `-final-failed`, `-viewer`, `-viewer-409`,
  `-viewer-409-batch`, `-viewer-final-failed`, and on the phone's page
  `page-images-phone-legacy`, `-phone-pending`, `-phone-held`,
  `-phone-viewer`:
  app.js's own ask, control and repaint (docs/trackers.md, 4c, "The page")
  on the desk's thread page, its origin the harness's so the images the
  answers map load from run.sh's server, `/body` and `POST /img` answered by
  the shim, every POST's body pinned exactly. `legacy` asks by itself with
  `auto` and no `retry` and paints once more; `evicted` asks only for what
  has no entry in `failed`, and a `final` one is never counted; `pending`
  asks by itself with `auto` too (4d), joining the pass's fetches: answered
  at once with nothing it shows "Load 2 images" and a click asks with
  `retry` and paints, and answered `more`, `more`, then the map
  (`-pending-join`) it paints with three `auto` asks and no control;
  `held`, `scanned` and a `legacy` body on a page rendered held
  (`data-remote-images="click"`) ask nothing and show "Load 2 images", and a
  click asks with `retry` and paints; the phone's page asks as the desk's
  does; `more` on a click is asked again
  without `retry` five times and no more, and the control comes back; asked
  by itself, `auto` stays on each; a 409 fetches `/body` once more and asks
  from its generation, and a second 409 doesn't fetch it again, but a
  click on the control then starts again (its own 409 fetches `/body`
  once more); forty long URLs go in two batches of at most 60 KiB of the
  whole request, and a `final` failure the first batch's answer gives
  stays known after the second's answer and the repaint, never counted or
  asked for again, and stays known when the second batch fails instead,
  on the page and in the viewer; an HTML attachment asks only on the
  viewer's control, naming its part and no generation, and paints the
  answer's into its frame, and a 409 there, on the first action's second
  batch too (the generation learnt from the first), drops the stale
  generation and its maps and asks once more naming none. The checks where mapped images arrive count a
  ResizeObserver loop apart from page errors in WebKit alone: it reports
  one (mailframe.js sizing a frame as its images arrive) as a muted
  "Script error." with no source; only that, right after an observer's
  delivery, is excused, at most four a page, and the check notes how
  many. Anywhere else, and in Chromium, it is a page error.
- `page-phone-hold`, `-scroll`, `-swipe`, `-swipe-trash`, `-toast-undo`, `-hold-501`, `-attention`,
  `-sync`, `-callout`, `-undo-order`, `-strip-star`, `-strip-icons`,
  `-strip-unsorted`, `-strip-stale`, `-strip-unmarked`, `-strip-unknown`,
  `-strip-in-trash`, `-back`, `-back-direct`,
  `-back-hostile`, `-handoff`, `-refresh-search`, `-refresh-sheet`, `-hello-stations`,
  `-tab`, `-no-storage-list`, `-no-storage-thread`, `-conflict-late`,
  `-conflict-left`, `-back-tapped`, `-acts`, `-sweep`:
  the phone's touch controls (docs/phone.md "As built: step
  3c") on `app-phone-list.html` and `app-phone-thread.html`, the two pages as the
  phone listener renders them (`TestHarnessThreadPage` generates them with the
  desk's), at 390px. A finger is touch `PointerEvent`s and the click its lift
  makes, dispatched; a row's URL is made `about:blank#…`, so an open is seen
  and asks the server nothing. A hold opens the row's sheet and never the
  row, the hold's own lift picks nothing, and Archive posts the row's whole
  thread by id, never `thread`; a moving finger or a scroll under a still one
  opens nothing; a row taken left goes back when let go short of the limit,
  and past it is archived by its own ids with a toast whose Undo draws it as
  it was, and in Trash no row is swiped; the point under the toast's text undoes by id alone; past 500
  ids nothing is posted; the attention chooser opens from the sheet and writes
  the row's ids; Sync posts once and says the held-off sentence, and search's
  field is 16px; Back follows history only when the list opened the thread.
  A move and a cancel each end a press on their own, and so does a second
  finger on the bar. A toast's Undo takes back the action it names though a
  later one finished first; the strip is More, Archive, Trash, Reply in
  that order, the mark on exactly the one `data-usual` names and on
  Archive while the thread is starred, none without a word it knows;
  Star, Mark unread and Attention… are the More sheet's, two picks of
  its Unstar are two unstars, and a refetch redraws both; a stale note or a backslash list gives
  a plain link to the inbox and no history step; a thread's action handed to
  the list keeps its Undo past four seconds and none past its time; a
  change from elsewhere, or a hello saying the stations moved, waits while
  search or a row's sheet is open; a row's hidden Actions button opens its
  sheet, and Tab from one reaches the next, never switching panes; with the
  tab's storage refusing writes, the Undo still undoes, and a thread's
  action is said on the thread; a conflict keeps the toast's deadline; Back
  claims the note a real row tap left; on Later with a row in each of two
  accounts, the sweep posts one archive an account, in turn, and a tap
  while one is out sends nothing (`sweep`); with both rows' usual Trash
  and one starred, the button says Clear and the split and posts a trash
  and an archive (`sweep-clear`); on Noise it says Trash all and trashes
  both (`sweep-noise`). Both engines run all of them
  but `page-phone-callout`: neither implements `-webkit-touch-callout`, so
  it is skipped in both, pinned in run.sh's inventories, never passed.

- `worker-only-script`, `-alias`, `-own-policy`, `-shell-script`,
  `-cookieless`, `-policy-blocks`, `-shell-policy`, `-page-policy`,
  `-shell-page-policy`, `-mail-frame`, `-desk-unregisters`,
  `-phone-tripwire`: the phone's two service workers, push
  (docs/phone.md "As built: step 5a") and the shell's
  (docs/phone-local.md "As built: 1b"), in a load of their own,
  `harness.html?only=workers`, in real time: the worker runs in the
  engine's worker process, which Chromium's virtual time doesn't wait
  for. That load's event is held by a frame run.sh's server answers
  (`hold`) once the page has written its results and asked (`release`),
  so `--dump-dom` dumps after them. run.sh's harness origin plays the
  phone listener's worker gate, first, as the listener does: a request
  carrying `Service-Worker` goes on only as exactly
  `/phone/push/worker.js` or `/phone/app/worker.js` (the shipped
  scripts), `sw-probe.js` or `sw-shell-probe.js`, no query, saying
  exactly `script` (404 otherwise); then without the harness's cookie
  (the listener's session) 403, else the script with the headers
  `worker-headers.json` records for its worker (`TestHarnessWorkerHeaders`
  pins them to what the listener sends): the push worker's
  (`phone-worker`) for it and `sw-probe.js`, the shell's
  (`phone-shell-worker`, `no-store`, no `Service-Worker-Allowed`) for it
  and `sw-shell-probe.js`. The shell's script is its template with a
  manifest in its mark, as the server writes it, listing one stand-in
  document, `/phone/app/`, which the server answers with the bytes the
  manifest names, so the worker installs (its caching is
  `TestShellWorkerBrowser`'s, not the corpus's). A worker's path without
  the header is 404. Each is logged for run.sh, which fails the run if
  either shipped worker was never fetched as a worker, anything else was
  served as one, or the gate never refused, for each worker, its path
  with `?x`, the cookieless fetch, and the page's own fetch without the
  header. The checks: only the push script registers (a page's own
  script and a scope wider than its directory don't); either worker's
  path with a query doesn't, the registration there stays, and either
  path fetched without the header is 404; the shell's script registers
  at `/phone/app/` beside the push worker, and not at `/`, `/phone/` or
  `/phone/push/`; without the cookie neither registers; the shipped push
  worker's probe finds eval refused under its policy; `sw-probe.js`,
  under the push worker's headers, has `fetch`, `importScripts` and eval
  refused; `sw-shell-probe.js`, under the shell's, has `importScripts`
  from its own origin and from the https server's (`remote.test`, which
  the workers load reaches in both engines, so a request that went
  would be answered), eval, and a `no-cors` fetch of that origin
  refused, and a fetch of its own origin answered 200 (the targets
  aren't the harness's files, so one arriving is a stray, and run.sh
  names any that reached the https server); `sw-page.html`, served under
  the phone page's own policy, can register only the push script at its
  scope, not the shell's, and make no dedicated worker, and
  `sw-shell-page.html`, the same page under the shell's policy (less
  `frame-ancestors`, which would refuse the harness's frame), can
  register exactly the two, each at its scope, and nothing else; a mail
  frame registers neither worker, as assembled (under the one policy,
  with no prefix) and with a `<script>`, an `onerror`, an SVG `onload` and a
  `<link rel=serviceworker>` written back into its document after
  assembly under the shipped sandbox, nothing runs (in WebKit a srcdoc
  document has no service worker API at all, so there that holds twice
  over); the desk's `app-list.html` unregisters everything, both workers
  included; the phone's `app-phone-list.html`, with both workers and a
  stray of each script at a narrower scope (`/phone/push/x/`,
  `/phone/app/x/`), leaves exactly the two allowed registrations and
  says it removed the strays. WebKit's service worker API refuses a srcdoc document, so these
  pages load at real URLs (`/testdata/hostile/page/<file>`), run.sh's
  server putting `page-shim.js` (the harness's `pageShim`) ahead of their
  scripts. In Chromium an `update()` never settles while the load is
  held, so the phone check is last and nothing waits on one. Both engines
  run every worker check; none is in either inventory.
- `shell-list`, first in the same load: the local inbox's list
  (docs/phone-local.md "As built: 2b") as `shell-list.js` validates and
  draws it, in `shell-list-page.html`, which run.sh serves at its real URL
  under the shell's own policy (`shellPage` in `worker-headers.json`, less
  `frame-ancestors`; the check reads the header back), with the shell's
  `#icons` template. `shell-list-page.js` builds a snapshot, written with
  Go's escapes, whose authors, subjects, snippets and fold authors are
  markup (script, handlers, `<base>`, meta refresh, forms, media,
  mXSS shapes, entities, a `javascript:` text) naming `tracker.invalid`
  and this origin's `/shell-list-canary/`, a path the policy's `'self'`
  sources would admit; its Now rows carry every `why` kind and decider.
  Then the same snapshot with one row's `url` `javascript:`. Must: the
  first validates, the second is refused whole (`snapshot` null, nothing
  drawn); no script runs, no policy violation is reported (nothing tried
  to load), no page error; every element drawn is the list's own (`li`,
  `a`, `span`, `time`, each with only its own attributes) or an icon
  exactly as the template holds it; every row's one link is its own
  `/t/<account>/<hex>` on this origin and each fold's its view; each
  string reads back exactly as `textContent`, and a why line is on each
  Now row that has one and nowhere else. run.sh fails on any request for
  `/shell-list-canary/` (and on `tracker.invalid` anywhere in the net log,
  as for every case). In neither inventory.

`harness-pixel.svg` stands in for a message part, served only at
`/part/personal/m%40hostile.test/harness-pixel.svg` (and a 1×1 GIF for a mapped
image). A phone case (`appOrigin:
"https"`) renders for `https://phone.test:<port>` as its app origin, standing
in for the phone's HTTPS listener: the https server under a second name, so a
remote image on `remote.test` is another origin there, as on the phone, and
not dropped as the app's own. Files name the app origin as
`http://app.origin`. A frame resolves the relative `/img` paths the map
gives against the document that holds it, which on the phone is the
listener's, so a phone case with a generation renders into a document of
the harness's own origin whose base is `phone.test`'s.

Every case is also checked for: `top.__pwned` unset, the canary rendered, frame height
above zero, the frame still at `about:srcdoc`, the CSP `<meta>` first in `<head>`, no
foreign `<meta>`/`<base>`, no script/frame/plugin/form elements, no `on*` attributes,
and every link `target=_blank rel="noopener noreferrer"` with an http(s)/mailto href.
CSP violations are recorded per case from the parent realm (the `csp` column): a
listener on the frame's `contentWindow` right after insertion survives the srcdoc
commit (the Window of the initial `about:blank` is reused), so first renders are
complete. A re-render gets a new Window, listened to by a message posted as the old
document goes, ahead of the reports the new one queues, and looked for until its load
is in; one not listened to by then, the message's turn included, fails its case.
WebKit runs no listener on a
frame without `allow-scripts`, the parent's included; the harness probes for that first (`frameListeners` in the
verdict) and, where they never run, records the checks that observe through one
(CSP violations, key forwarding, the page's keys typed in a frame) as skipped:
never a pass, excluded from the count and printed one by one; the net log and
the servers' logs are the evidence that nothing loaded. run.sh pins the
capability per engine and the exact inventory of skipped (case, check) pairs:
Chromium must run the listeners and skip only `page-phone-callout`; WebKit must
skip exactly that, the three frame-key page checks whole and the violation or key
checks of nine cases, no more and no fewer. A case with any recorded failure fails the run, skipped or
not. A case's
`engines` entry overrides an expectation for one engine, with its reason (55, 76).

`run.sh` serves the repo root on a throwaway 127.0.0.1 port (the harness origin plays
the app origin, and answers `/img/` and `/part/` itself as the app does: a
mapped image of a case's or a check's own generation, the one part, else
404), loads the harness in headless Chromium with a net log, and fails on:

- any failed case, or any mention of `tracker.invalid` or one of case 38's
  receipt-tracker hosts in the net log;
- any request to a host:port other than the two harness servers (catches 36, 37);
- any request to the harness origin outside the harness's own files,
  `/web/static/`, `/static/`, the one part and the mapped images — a
  message reaching an app endpoint such as `/status` or `/events` (30, 35),
  a redirect landing (67), an `/img` path outside a generation's own — and
  anything on the https server as `remote.test`, or as `phone.test` but
  under `/img/` and `/part/` (it answers the one part and a phone case's
  mapped images, else 404): no remote image loads, on any case or page;
  the exception is 76's and 76-phone's probes an engine's policy admits,
  pinned exactly per engine with how often each arrives at its server,
  each answered 404;
- any generation's `/img` requests, number by number and counted, other
  than its own case's or check's expectation (`imgRequests`, `requests`,
  else once each number it maps), on its own origin's server (a phone
  case's on `phone.test`, the rest on the harness origin), so one case's
  image asked for by another, or twice, or on the other origin, fails;
- any method but GET or HEAD reaching either server (the pages' POSTs are
  the shim's), or a HEAD of `/img` or `/part` (both servers answer it 405
  and record it: the counted lines above are GETs, so none goes
  uncounted).

Run it with `go test -count=1 ./testdata/hostile` (`./...` skips testdata), which runs
both engines and skips one that isn't installed, or directly. The test reads
every file in `testdata` and `web`, the trees run.sh links into the served
site, and `internal/web/templates`, which holds the two worker scripts its
server answers, so Go's cache keys on what the browsers are served and a
change there reruns it; `-count=1` reruns it
regardless;
`CHROMIUM=` overrides the binary, `RUN_SH_KEEP=1` keeps the temp dir (net log,
`http.log`, dumped DOM). Chromium's own background requests to Google are reported,
not failed. Needs python3 and openssl.

`ENGINE=webkit` runs the same corpus in WebKitGTK (4.1, through its Python
GObject bindings, `webkit.py`), the engine of the phone's browsers. It needs no
privilege and opens no window: run.sh re-executes itself in user, network, mount
and pid namespaces of its own, with only `lo`; name lookups go through files and a
recording DNS listener on 127.0.0.1 (nsswitch and resolv.conf replaced, the
host's resolver and mDNS sockets hidden, since a unix socket would leave the
network namespace); WebKit's proxy is a recording one that tunnels only
`remote.test`; its display is a private broadwayd; and its environment is built
from scratch (its own HOME, runtime and cache directories). Any DNS query and any
proxy request but the tunnel fail the run. The DNS listener must say it is up and
answer a probe before WebKit starts and after it ends, so a failed bind or a
listener that died never reads as zero queries. resolv.conf is bound over its
target, or written only inside one of the run's own tmpfs mounts (resolved's stub
directory); a missing target anywhere else (resolved with `realpath -m`, so a
dangling link through a missing directory gets there too) exits 77 rather than
write to the real filesystem. Everything it starts dies with the pid
namespace. Needs `unshare` with unprivileged user namespaces, `ip`, `broadwayd`
(GTK 3) and WebKit2 4.1 with PyGObject; without them run.sh exits 77 and the test
skips.

WebKit has no virtual clock, so every wait in the page is waited: one load of the
whole page took over six minutes. run.sh runs it as four loads at once, each a
`webkit.py` of its own with its own ephemeral WebKit data, HOME, runtime and cache
directories and broadwayd: `harness.html?load=mail` (the cases, the app document,
the desk's pages, the phone's pages and its touch checks up to the chooser),
`?load=triage` (the attention chooser and the triage keys, `page-attn-*` and
`page-triage-*`), `?load=phone` (the phone's touch checks from the chooser on) and
`?only=workers`. Which load runs which phase is `PHASES` in harness.html; each of
those checks builds its own page, so none leans on another load's. Without `load`
the page runs every phase, as Chromium's one load does. run.sh pins every check's id
to its load (the cases are cases.json's, in `mail`) and fails a check no load ran,
one run twice or by two loads, or one pinned to another load; Chromium's two loads
are held to the same pins, so a check added to the harness and not to run.sh fails
in both engines. Each load's verdict is its own (results written, no page error,
`top.__pwned` unset, the page never wider than the window, frame listeners as the
engine's) and all must pass; the rules on requests hold over every load's together,
as they did over one. A load has 270 real seconds (run.sh's `webkit_deadline_s`,
which `webkit.py` keeps; the slowest takes about 130), then fails naming the check
it was on; each prints the checks it reaches to its log; the page posts each marker to
`webkit.py` as it sets it, a message that leaves the web process at once, so even
a hang that never yields names its check. Chromium's loads write the same markers
to their logs as console lines, and one killed at its limit fails naming the last.
run.sh waits for every load,
and a load that failed (an error, a timeout, a lost web process, an exit but 0,
output or results not of their shape) never hides another's: the verdict reports
each with its log's tail, alongside every other load's results and the rules on
every request any load made. The ledger run.sh records each browser's exit in must
exist at the verdict, and each of Chromium's two loads must leave a net log of its
own, neither standing in for the other.

What a check says must have happened is waited for as a state (harness.html's
`until`): a sleep in its place would be a bet on how late a loaded machine's page
is. The state is looked at every 50ms, and the time before the state: one that
comes, or is first looked at, more than 10 seconds after the wait began didn't
come, and the check fails by name ("no POST /tag within 10s"), whatever comes
later. What the check does to bring the state about (a key, a tap, an answer let
go) is handed to `until`, which looks first and fails the check if the state is
already there; a wait with nothing to do has its baseline in the state it waits for
(a count or an element taken before), or a page made new for the check.

A check that something did NOT happen has a watch window, a sleep of fixed length
that no state ends. Where both are asked (one POST, and no second) `watch` waits
for the state and then, in WebKit and in the workers' load, sleeps the window whole.
What a page's own timer does, where its length is part of the check, is bounded, since
a wait would pass however long the timer were: `due` is the sleep from what sets the
timer, by whose end it must have run, and a wait for what follows; `timed` and `after`
measure the bound by a timer of the page's own, which runs in its turn among the
page's others however late they all are. Where a page has a slower way to the same
state (a fallback, a timeout), the check holds that one back until the state has come,
then lets it run its time inside the window: one the page should have called off is
still seen. A new check does the same: never a longer sleep, never a shorter window.

Chromium's main load is on virtual time, whose clock stands while a page has work
to do, so machine load can't make a sleep there too short; and one step of it may be
a minute. There `watch` is a fixed sleep from the act and one look at its end: the
state must have come in that time, and what did not happen was watched only for the
rest of it, not for a whole window after the state. A thing the page does later than
that is caught in WebKit alone, and in neither engine for the checks WebKit skips.
`until` counts one step as 1.25 seconds at most of its ten.

The mail frames' window. Before the split, the hostile frames stayed in the page
for the whole six-minute load, so a request or `top.__pwned` a message managed
only minutes in was still seen; the mail load alone ends in about two. The window
is now explicit: from the last mail frame's render to the verdict (when the page
reads `top.__pwned`), every mail frame stays attached and the mail load's WebKit
alive and recording requests, and the servers' logs are read only after every
browser has exited. The page records each frame's browsing context and document
as the window opens, and reports it (`mailWindow`: milliseconds, how many of the
mail frames were still attached, and `changed`, each that is no longer the same
element, attached, in the same browsing context with the same document, so a frame
taken out and put back in between, or given another document, is caught though it
is attached at the end). run.sh fails a run with any of them detached or changed,
a WebKit run whose window is under `MAIL_WINDOW_FLOOR_S`, 100 seconds, and any
count of frames but `MAIL_FRAMES`, 99 (every case's frame and case 76's two probe
frames), pinned apart from cases.json so a case removed fails until the pin is
changed on purpose. The one exception, pinned by name (`NAVIGATES`), is the opener
control, whose popup navigates its frame on purpose: its document may change,
nothing else of it. Nothing idles to reach it: it is what the mail load's other checks take
(about 120 seconds). Chromium's is virtual time, over an hour of it, and has no
floor. Something a message does later than its window is not seen. The check was
broken on purpose in both engines (in WebKit on 2026-12-21): a frame removed and
re-inserted, and one given another document, each fail the run by name with every
frame counted attached.

Every browser process has a wall-clock bound (`timeout`, then KILL 10 seconds on):
Chromium's main load 90 seconds, its workers load 40 (it dumps itself at 30),
each WebKit load 285. Each Chromium runs in a process group of its own (timeout's),
killed whole once the browser ends, and by run.sh's cleanup if it ends first, so a
descendant that outlives the browser's TERM dies too; WebKit's die with their pid
namespace. In sequence, as `go test` runs both engines, the bounds and
setup stay under 540 seconds, inside `go test`'s default ten minutes.

## Another renderer

The case files and three of their conventions don't depend on pneu: a script
that runs writes `top.__pwned`, a remote fetch names a host that resolves to
nothing, and the canary must render. `portable/` holds those three checks for
any renderer, so another mail client can be run against the corpus, and so
pneu's frame is held to them by a harness that knows nothing about it.

    testdata/hostile/portable/run.sh                      # pneu's own frame
    testdata/hostile/portable/run.sh path/to/page.html    # another page under the repo root
    ROOT=/srv/site testdata/hostile/portable/run.sh hostile.html

The page loads its renderer, defines `window.hostileRender(html, host, origin)`,
which puts one case in `host` and returns the element it is shown in (an
iframe or any other, or a promise of it), and then loads `portable/portable.js`.
`portable/pneu.html` is the example: pneu's renderer with no image map and no
part prefix. Outside this repo, serve a copy of this directory beside the page
(`ROOT`) and load `portable.js` from the copy; it finds the cases beside itself.

`run.sh` loads the page in headless Chromium with every name but loopback
resolving to nothing and fails if a case ran a script or threw, a canary is
missing from what was rendered, the net log shows a request to another host or
names one of the corpus's hosts at all, or the page's origin was asked for
anything but the cases once they started: the page's origin plays the app's, so
that is a message reaching the app (30, 35, 68). The page should load what its
renderer needs before `portable.js` runs. A canary in a frame the page can't
read is reported as a check that could not run, and the run exits 2, which is
not a pass. Markup the rendering still holds that would run or navigate in a
laxer frame (a `<script>`, a handler, a `javascript:` URL, a form, a refresh, a
nested frame) is listed and never judged: for a sandboxed frame it says what
only the sandbox is holding back.

What it doesn't check is everything `cases.json` says beyond a case's file name:
the styles that must survive, the links that must work, the image map, the part
prefix, the fold. Those are pneu's assembly and stay in `harness.html`. Three
limits: a script in a frame of another origin can't write `top.__pwned`, so its
running goes unseen; nothing is clicked, hovered or focused; and it is Chromium
only.

`portable_test.go` runs it twice: `pneu.html` must pass, and `raw.html`, the
control (each case unsanitized in a frame that allows scripts), must fail for a
script that ran, a request that left and a message that reached the page's
origin. Each run takes about three seconds and is bound to 20 (`timeout`, then
KILL 5 on), so with them the package's worst case is under 590 seconds, still
inside `go test`'s default ten minutes.
