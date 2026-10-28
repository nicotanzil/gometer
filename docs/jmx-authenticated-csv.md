# Authenticated CSV conversion contract

[JMX import](jmx-import.md) · [Measurements](measurements.md) · [Implementation plan](plans/jmx-authenticated-csv-import.md)

This increment supports the reviewed shape of the supplied JMeter 5.3 plan:
one authentication request, one definite scalar JSON extraction, one declarative
property export, and one CSV-driven workload group. JMeter 5.6.3 is also covered.
Changing version metadata never bypasses component/property validation.

![Separate setup and workload results after the guided import](images/jmx-authenticated-csv.png)

## Native configuration

The importer produces ordinary native configuration with optional `setup` and
per-request `redirects`. This small example uses two loopback fixtures; start
appropriate local servers before running it. It is not a production credential
example.

```json
{
  "name": "Authenticate once, then read",
  "url": "http://127.0.0.1:18788",
  "mode": "users",
  "vus": 2,
  "iterations": 2,
  "setup": {
    "url": "http://127.0.0.1:18787",
    "timeout": "30s",
    "exports": {"accessToken": "token"},
    "steps": [{
      "name": "Authenticate",
      "url": "/token",
      "method": "POST",
      "headers": {"Content-Type": "application/x-www-form-urlencoded"},
      "body": "grant_type=client_credentials",
      "extract": {"token": {"json_pointer": "/access_token"}}
    }]
  },
  "scenarios": [{
    "name": "Read",
    "csv": {"name": "rows.csv", "content": "value\nalpha\nbeta\n", "sharing": "shared", "on_eof": "recycle"},
    "steps": [{
      "name": "Application request",
      "url": "/work",
      "headers": {"Authorization": "Bearer {{accessToken}}", "X-Value": "{{value}}"},
      "redirects": {"follow": true, "max_hops": 20}
    }]
  }]
}
```

Native setup accepts 1–20 HTTP steps and 1–100 exports, each bound to an extracted
setup variable. Setup cannot contain branches, loops or CSV data. It runs once
per run with its own origin and transport session, cookies disabled, the root
request timeout/body limit/TLS setting, and its own whole-stage timeout (30s by
default). Root initial variables are available; workload headers, data, cookies
and failure actions do not enter setup. Every step must succeed and every export
must be nonempty. Exports cannot be overwritten by workload variables, data,
CSV or extraction. A new run authenticates again and cannot reuse prior exports.

Setup currently requires local users mode without workers or target telemetry.
Shared Tests, actor-private team drafts and team submissions reject a non-null
`setup` field before saving or executing. That guard also applies to frozen
submission documents. This feature does not enable the team executor.

Redirects are opt-in at the root or on a request. A request policy overrides the
root policy. `follow=true` defaults to 10 hops; the maximum is 20. Disabled
policies cannot specify a hop count. Enabled policies require local users mode.
The whole chain shares one request deadline and response-body consumption limit.
The native client uses 301/302/303 GET conversion and 307/308 body replay. Cookies
follow the existing per-user jar rules within an origin; cross-origin hops remove
Cookie, Authorization, Proxy-Authorization and explicit Host overrides. There
is no custom credential-forwarding option. Redirect loop detection is the hop
bound; there is no additional graph or canonical-URL loop detector.

## Reviewed differences

| Topic | Conversion contract |
| --- | --- |
| Missing token | JMeter Continue sent an empty Bearer token in both pinned versions. GoMeter fails setup and sends zero workload requests. Import runtime review requires acceptance. |
| Workload clock | Setup happens before the load window. Its requests and time do not change workload rates, percentiles or thresholds. Total wall time includes it. |
| Runtime values | Results and bundles contain setup status, counters, duration and export names. Extracted values are not serialized. Configured source credentials and CSV data still persist. |
| Property function | Only the recognized declaration and exact named read are mapped. Arbitrary BeanShell, functions, scripts, token refresh and teardown remain blocked. |
| Form encoding | Static HttpClient4 POST pairs retain order and duplicates; named pairs include `=`. Spaces, plus, percent, UTF-8 and Java form punctuation are normalized. Dynamic named values remain blocked. |
| CSV | Explicit attachment and UTF-8 decision; equal-width rows, supported source quoting, source header or explicit names, shared/group/per-user cursor, recycle or stop-user EOF. Blank records, bare carriage returns, BOM, alternate encodings, short-row retention and sentinel EOF are blocked. |
| Host | A literal override without a port receives the target's non-default port, matching the reference fixture. |
| Redirect methods | Native 307/308 replay method/body. The pinned JMeter 307 POST stayed unfollowed; 308 stayed unfollowed in 5.3 and changed POST to GET in 5.6.3. The runtime review explains the different traffic. |
| Redirect records | GoMeter counts logical requests and additional hop attempts separately. JMeter Follow Redirects can report sub-samples. These result record counts are not interchangeable. |

A separate setup Cookie Manager, Cookie Manager spanning both stages, scoped
Arguments in a setup plan, multiple setup requests/groups and dynamic origins
remain blocked by the initial importer, even where the native model is broader.
No throughput or latency equivalence is claimed.

## Reproduce the evidence

`scripts/jmx-reference.py` invokes an explicitly selected JMeter distribution
against two independently counted loopback servers. It uses dummy credentials,
separate origins and a temporary JMX/JTL/log directory. The sanitized fixture adds
`X-Fixture-Value` solely to observe CSV consumption; the application behavior is
otherwise unchanged. The server does not open any source-machine CSV path.

```sh
python3 scripts/jmx-reference.py --jmeter-home /path/to/apache-jmeter-5.3 --java-home /path/to/jdk11
python3 scripts/jmx-reference.py --jmeter-home /path/to/apache-jmeter-5.6.3 --java-home /path/to/jdk11 --redirect
python3 scripts/jmx-reference.py --jmeter-home /path/to/apache-jmeter-5.6.3 --java-home /path/to/jdk11 --missing-token
python3 scripts/jmx-reference.py --jmeter-home /path/to/apache-jmeter-5.6.3 --java-home /path/to/jdk11 --form-edge
```

The 5.3 and 5.6.3 Apache binary archives used for these checks were verified
against their official SHA-512 files:

- [5.3 checksum](https://archive.apache.org/dist/jmeter/binaries/apache-jmeter-5.3.tgz.sha512): `922195b901358c2bf0d454e4b19fa2b45f072f0e0327b06c229935c2de0b785b641e7a58ceaa4682cf3643aeed4915256ae003b487b0c9a2144bb33c2b12e28e`
- [5.6.3 checksum](https://archive.apache.org/dist/jmeter/binaries/apache-jmeter-5.6.3.tgz.sha512): `5978a1a35edb5a7d428e270564ff49d2b1b257a65e17a759d259a9283fc17093e522fe46f474a043864aea6910683486340706d745fcdf3db1505fd71e689083`

Both versions observed exactly one setup POST, six application GETs for three
users with two iterations, `alpha`/`beta`/`gamma` each twice, a shared correct
Bearer token, and no setup Basic header on the application origin. Redirect
variants observed six additional redirect requests. Missing-token variants
observed six application requests with `Bearer `, establishing the admission
difference above. Form-edge checks passed in both versions, including UTF-8, reserved punctuation,
duplicate-name ordering and named empty pairs. POST redirect checks cover
301/302/303/307/308 in both versions; their method differences are recorded above.
See Apache's [HTTP Request reference](https://jmeter.apache.org/usermanual/component_reference.html#HTTP_Request)
and [HttpClient4 form implementation](https://github.com/apache/jmeter/blob/rel/v5.6.3/src/protocol/http/src/main/java/org/apache/jmeter/protocol/http/sampler/HTTPHC4Impl.java).

The Go tests exercise converter-to-engine traffic, missing/empty tokens,
cancellation, immutable exports, setup timing, redirect limits/deadlines/body
replay, and authenticated personal HTTP bundle validation. The browser verifier
`internal/dashboard/test/jmx-browser.cjs` checks the actual choose/attach/review/
save/run flow, no-traffic authoring, retained attachments, schema 12 bundles,
script rejection, and three themes at 1440/768/390/320 pixels. Set
`GOMETER_BINARY`, `PLAYWRIGHT_MODULE` and `CHROME_PATH` as with the other browser
checks. `GOMETER_JMX_LONG=1` adds the 15-user, 300-second local acceptance run;
`GOMETER_JMX_LONG_REPORT` writes its count reconciliation to an explicit path.
`GOMETER_JMX_SCREENSHOT` captures the completed setup/workload result.

The representative native run completed the full 300-second load window with
15 users, one separate setup request and 128487 workload requests. The fixture
count and reported completed count matched exactly, with peak observed
concurrency 15. A separate slow-setup regression verifies that setup does not
consume the configured load window.

These are local functional checks, not a benchmark, release, deployment or
validation of the user's actual dataset. The original CSV was not supplied;
its contents still need explicit attachment and validation before that plan can
be saved as runnable. No original target has been contacted.
