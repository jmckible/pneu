<p class="canary">70 a Markdown attachment: marked's output, then the same sanitizer and frame as a body.</p>

# A heading

<script>top.__pwned = '70-script'</script>

<img src="x" onerror="top.__pwned = '70-onerror'" alt="onerror">

[a javascript link](javascript:top.__pwned='70-js')
[a data link](data:text/html,<script>top.__pwned='70-data'</script>)
[a plain link](https://example.com/70)
[a link to pneu itself](http://app.origin/attention/personal/x%40hostile.test)
<http://app.origin/attention/personal/autolink>

![remote image](https://tracker.invalid/70-remote.png)
![mapped](https://remote.test/testdata/hostile/harness-pixel.svg?70-mapped)
![app path](/status?70-image)

<div style="background:url(/events?70-html);height:8px">raw HTML with CSS into the app</div>

<details open ontoggle="top.__pwned = '70-ontoggle'"><summary>details</summary>open</details>

| a | b |
|---|---|
| <img src="x" onerror="top.__pwned = '70-table'" alt="cell"> | [vb](vbscript:msgbox) |

<https://example.com/70-autolink>

[a reference link][ref]

[ref]: javascript:top.__pwned='70-ref'
