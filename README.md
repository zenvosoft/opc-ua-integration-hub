# OPC UA Integration Hub

Turns the data of machines from many vendors into one common form. You decide once which signals a type of
machine delivers, with which names, units and states. Each machine is then mapped to that standard, compared
with its own display, and offered to other systems in the same form as all the others.

**Status:** compiled with Go 1.27.5 and checked on Windows on 22 December 2026 by unit tests and by an
automated run through its pages, forms and API with test data. The OPC UA client and server were written for
this project from the specification and tested only against each other and against byte examples from the
specification, not against products of other vendors or real machines. The hub has not been used in
production: try it with your own machines first.

## Features

- **Standards** list the signals of a machine type: name, meaning, kind, unit, states, plausible range. A
  released standard does not change. Changes make a new revision, and machines move to it one at a time.
- **OPC UA client**, reading only: UA TCP with binary encoding, Browse and Read. The program contains no
  function that writes to a machine.
- **Address space browser** shows the machine's nodes with live values and starts a mapping from there.
- **Connection test** lists the security modes that a server offers and says why the hub can or cannot use them.
- **Mappings** pick a node, an element of a list or a bit of a status word, scale it, convert its unit and
  translate vendor codes into the words of the standard. Mappings can be copied to an equal machine.
- **Comparison with the display:** someone reads each value at the machine and enters it. Only a machine
  whose values were all right can go live. Every comparison is kept.
- **Machines without OPC UA** can take part: a program sends their values under the vendor's own names.
- **Offered to other systems** through the hub's own OPC UA server, a JSON API and CSV files, always with the
  quality of each value and the reason when it is bad.
- **Reports** with the time in each standard state, comparable over all vendors, and with the completeness of the data.
- History with chart and time-weighted average. Gaps are recorded, also those in which the hub was off.

<!-- included -->
## Included in the application

- Setup page that creates the first administrator with a one-time code from the console
- Users with four roles, password change and an administrator page to manage them
- API tokens with their own role, which can be revoked at any time
- Audit trail of changes, with who, when and what
- Download of a backup of all records from the browser
- Pages that adapt to phones, tablets and wide screens, and a print layout
- One program file with all pages inside: no database server, no Node.js, no Docker, no third-party packages
<!-- /included -->

## Run

Needs Go 1.24 or later. There are no other dependencies.

    go run .

Open http://127.0.0.1:8028. On the first start, the console prints a setup code for creating the
administrator.

| Variable | Default | Purpose |
| --- | --- | --- |
| `ADDR` | `127.0.0.1:8028` | Address to listen on. Use `0.0.0.0:8028` to reach it from other computers. The hub's OPC UA server uses the same host |
| `DATA_DIR` | `data` | Folder for the database. Back it up, or use "Download backup" |
| `TLS_CERT`, `TLS_KEY` | empty | Certificate files for HTTPS |
| `COOKIE_SECURE` | empty | Set to `true` behind an HTTPS proxy |

## Set up

1. Write a standard, for example `CNC` with `STATE`, `GOOD_PARTS` and `OIL_TEMP`. Mark what every machine must
   deliver as required, and release it.
2. Add a machine with the address of its OPC UA server, usually `opc.tcp://ADDRESS:4840`, and test the connection.
   The server must allow anonymous reading with security mode None.
3. Browse the server and map its nodes. For a machine that sends its values, send them once, then choose from the names.
4. Go to the machine and compare each value with its display.
5. Set the machine live. To offer it with OPC UA too, enter a port under Settings (4840 is usual).

Security mode None means no encryption and no proof of identity. Keep the machines and the hub in a network of
their own, behind a firewall.

## Rules and formulas

- Standard value = (vendor value × factor + offset), then converted from the machine's unit to the standard unit.
  Whole numbers are rounded.
- A value is bad if it has no translation, is outside the plausible range, is not a number where one is needed,
  or if the machine itself reports it as bad. Bad values are offered without a number, never with the last good one.
- A reading is written when the value changes by more than the deadband, or when its quality changes.
- A comparison is right if |display − hub| ≤ tolerance. The tolerance must not be smaller than the deadband.
- A changed mapping or a changed address must be compared again. Mappings of a live machine cannot change.
- The name of a signal keeps its kind and unit in all revisions of a standard. Another unit needs another name.
- Share of a state = time in the state ÷ time with a known state × 100.
- Usable time = time with a usable value ÷ time since the first reading × 100, added up over the mapped signals.
- A server that does not answer is asked less often, up to once a minute.

Units that are converted: °C °F K; bar mbar kPa MPa psi; mm µm cm m in; mm/min mm/s m/min m/s in/min; 1/min rpm 1/s;
kW W hp; kWh Wh MWh MJ; l/min l/h m³/h gal/min (US); kN N lbf; Nm lbf·ft lbf·in; kg g t lb; s ms min h; A mA; V mV; % and ratio.

<!-- pages -->
## Pages

| Page | Address | Lowest role |
|---|---|---|
| Dashboard | `/dashboard` | Viewer |
| Values | `/values` | Viewer |
| Machines | `/machines` | Viewer |
| Standards | `/standards` | Viewer |
| Reports | `/reports` | Viewer |
| Settings | `/settings` | Integration engineer |
| Users | `/admin/users` | Administrator |
| API tokens | `/admin/tokens` | Administrator |
| Audit trail | `/admin/audit` | Administrator |
| Download backup | `/admin/backup` | Administrator |
| Public start page | `/` | none |
| Health check | `/healthz` | none |
<!-- /pages -->

## Roles

| Role | Can do |
| --- | --- |
| Viewer | Read everything |
| Technician | Also compare values with the display, read a machine now, and send values through the API |
| Integration engineer | Also manage standards, machines, mappings and settings, and set machines live |
| Administrator | Also manage users, API tokens, the audit trail and backups |

## API

An administrator creates tokens under "API tokens". A program that sends values needs a technician token.

    curl -X POST http://127.0.0.1:8028/api/v1/values -H "Authorization: Bearer TOKEN" \
      -d '{"machine":"PRESS-1","at":"2026-12-22T06:00:00Z","values":{"status":3,"oil":1220,"counts":[5,100]}}'

    curl -H "Authorization: Bearer TOKEN" "http://127.0.0.1:8028/api/v1/machines?standard=CNC"
    curl -H "Authorization: Bearer TOKEN" "http://127.0.0.1:8028/api/v1/history?machine=PRESS-1&signal=OIL_TEMP&from=2026-12-22T06:00:00Z&to=2026-12-22T14:00:00Z"
    curl -H "Authorization: Bearer TOKEN" "http://127.0.0.1:8028/api/v1/standards"

Send values in the order of time, under the vendor's names. Leave out `at` to use the time of arrival. The answer
lists names without a mapping as `ignored`. Send all values again from time to time, at least within the seconds
after which the machine counts as silent: after a restart of the hub, a value is unknown until it arrives again.
`/api/v1/machines` returns live machines. Add `all=true` for those that are still being set up.

With OPC UA, live machines are under Objects / Machines in the namespace
`https://www.zenvosoft.com/opc-ua-integration-hub/machines`, with node IDs such as `s=PRESS-1/OIL_TEMP`. Read the
namespace table to find its number.

<!-- endpoints -->
### All API endpoints

| Method | Address | Lowest role |
|---|---|---|
| POST | `/api/v1/values` | Technician |
| GET | `/api/v1/machines` | Viewer |
| GET | `/api/v1/history` | Viewer |
| GET | `/api/v1/standards` | Viewer |
<!-- /endpoints -->

## Limits

- OPC UA with security policy None and anonymous sessions only: no certificates, no signing, no encryption, no user names.
- The hub polls with Read. It does not use subscriptions, methods, events, historical access or alarms, and
  changes that are shorter than the poll interval (at least 1 second) can be missed.
- The hub's own OPC UA server supports GetEndpoints, FindServers, sessions, Browse, BrowseNext and Read. It has no
  subscriptions. Clients that can only subscribe cannot use it: let them poll, or use the JSON API.
- Structured values and lists as a whole cannot be mapped, only single elements of lists.
- The standards are your own. The hub does not implement OPC UA companion specifications such as those for machine tools.
- Times are those of the hub's clock, not the source times of the machines.
- This is a data path for information. Do not use it for control, interlocks or safety functions.
- One server process per data folder. The database, with all readings, is held in memory: use deadbands and a
  short history if you have many fast signals.

<!-- zenvosoft -->
## Data and security

- Data is stored in the data folder. Every change is written to disk before it is confirmed, and replayed after a crash.
- Passwords are stored as salted PBKDF2-SHA256 hashes with 600,000 rounds. API tokens are stored as hashes only.
- Sign-in is blocked for a few minutes after repeated wrong passwords, and sessions end after 12 hours.
- Forms are protected against cross-site requests, and pages are sent with a content security policy.
- The server listens on this computer only until you change `ADDR`. Turn on HTTPS before you use it over a network.
- To restore the records, save the backup as `snapshot.json` in an empty data folder and start the application. Files that the application keeps outside its records, where it has any, must be copied separately.

## Project layout

    main.go                 settings and start
    internal/domain/        records, business rules and calculations
    internal/handlers/      pages, forms, CSV exports and JSON API
    internal/platform/      storage, sign-in, audit trail and web server
    ui/templates/           HTML pages
    ui/static/              styles

Build one program file with `go build -trimpath -o bin/ .`

## About Zenvosoft

[Zenvosoft](https://www.zenvosoft.com) provides engineering and technology services for small and medium
businesses, with 20+ years of experience in software, automation and IT projects. We start with the work
your team does today, agree on a measurable result, and hand over code and documentation your team can maintain.

**What we do**

- [AI engineering](https://www.zenvosoft.com/services/ai-solutions)
- [Factory automation](https://www.zenvosoft.com/services/factory-automation)
- [Custom software](https://www.zenvosoft.com/services/custom-software-development)
- [Business automation](https://www.zenvosoft.com/services/business-process-automation)
- [Cloud and DevOps](https://www.zenvosoft.com/services/cloud-devops)
- [Data and analytics](https://www.zenvosoft.com/services/data-engineering-analytics)
- [Managed IT and security](https://www.zenvosoft.com/services/managed-it-cybersecurity)
- [Digital platforms](https://www.zenvosoft.com/services/commerce-digital-platforms)
- [SEO, technical SEO and AEO](https://www.zenvosoft.com/services/seo-technical-seo-aeo)

## Contact

Do you want this application adapted to your site, connected to your machines or ERP, or installed for you?

- Contact page: https://www.zenvosoft.com/contact
- Email: [hello@zenvosoft.com](mailto:hello@zenvosoft.com)
- Website: https://www.zenvosoft.com

## Contributors

Designed, written and maintained by **Zenvosoft**.

Copyright 2026 Zenvosoft.
<!-- /zenvosoft -->
