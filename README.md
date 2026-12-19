# QuickBooks Sync for Togavsu

A Togavsu invoice, payment, or trust entry shows up in QuickBooks Online within seconds of each change, and a nightly reconcile at 2 or 3 a.m. Central catches anything missed. Data moves one way; the module never writes a Togavsu money record.

Trust deposits and withdrawals post to the client trust liability account. The one trust movement that reaches income is a transfer from trust to operating that pays no invoice. It posts to the earned-from-trust income account.

## What lands in QuickBooks

| Togavsu | QuickBooks |
| --- | --- |
| A billed contact | Customer |
| Sent, viewed, or paid invoice | Invoice, line for line, with QuickBooks email and online payment off |
| Invoice write-off | Credit memo, applied by a zero payment |
| Completed operating payment | Payment, applied to its invoice, into Undeposited Funds or the operating bank |
| Payment reversal | Void of that payment |
| Trust deposit | Journal entry: debit trust bank, credit client trust liability |
| Trust withdrawal or refund | Journal entry: debit client trust liability, credit trust bank |
| Trust transfer to operating that pays an invoice | The trust side as above, plus a payment into the operating bank applied to the invoice |
| Trust transfer to operating that pays no invoice | Four lines, adding the operating bank and the earned-from-trust income account |
| Expense | Only in purchases mode: a purchase to the client costs account |

A payment into trust posts through its trust ledger entry. Draft invoices and records dated before the sync start date don't sync. Every posting rule is in [docs/SPEC.md](docs/SPEC.md).

**Customers.** When QuickBooks already has a customer with the exact same name, and its notes name no other Togavsu contact, the module adopts it. If a vendor or employee holds the name, the new customer gets the Togavsu contact ID added, as in `Jane Sample (0190f3c2)`. Every entity the module makes carries a note such as `Togavsu invoice 0190f3c2-...`, which traces it back to Togavsu.

**Walls.** A walled matter's invoices, payments, expenses, and trust entries don't reach the module. A client whose every matter is walled gets no customer in QuickBooks. When a wall comes down, its records sync on the next nightly reconcile or **Sync now**.

## What stays out of QuickBooks

- Opening balances and history before the start date stay with the accountant, who books them in QuickBooks.
- Sales tax, multicurrency, classes, locations, and sub-customers per matter aren't supported.
- Bank feeds and bank reconciliation happen inside QuickBooks, as does grouping Undeposited Funds into deposits.
- Overhead expenses, payroll, vendors, and bills don't sync; Togavsu doesn't keep them.
- Time entries reach QuickBooks only as invoice lines.
- QuickBooks Desktop isn't supported.

## Who sees what

Admins and accountants get the **QuickBooks** tab in the sidebar's Money section and a **QuickBooks sync** home-screen widget, and either role can retry a failed item. Accountants can look at the **QuickBooks setup** tab; only admins change anything there. Attorneys and staff see a QuickBooks tab on each matter with the sync state of its records.

## Set it up

An admin does every step. The module starts on Intuit's sandbox; the firm's real QuickBooks Online company comes in at step 10.

1. In the Intuit developer portal, make an app and copy its client ID and client secret.
2. Install the module from **Administrative > Modules and marketplace**, or download `quickbooks.signed.json` from this repository's release page and use **Install from a file**.
3. Approve all twelve permissions, every one required, and the four Intuit addresses.
4. On the QuickBooks Sync card, fill in the client ID, the sync start date, and the account and item mapping (below).
5. Open **QuickBooks setup** from the home screen and register the redirect URI it shows in your Intuit app. It looks like `https://<your Togavsu address>/m/quickbooks/oauth/callback`.
6. Paste the client secret into **Client secret** on that tab and save. Togavsu keeps it encrypted with the QuickBooks sign-in tokens.
7. Press **Connect**. Intuit's sign-in opens in its own window; pick the company and approve.
8. If your company lacks the default accounts and items, press **Create missing accounts and items**. It never creates a bank account.
9. In the **Trust bank map**, give each trust account its own QuickBooks bank account. Unmapped trust accounts use the default trust bank from settings.
10. Once the sandbox looks right, move to the real company. If the sandbox synced anything, first run **Reset sync** on the setup tab and type `RESET`; that clears the sync records and keeps the log. Then set **Which QuickBooks Online API the connection uses** to `production` and connect the real company. Every page shows a Sandbox banner until you do.

The same Reset applies any time an admin connects a different company. Without it, Togavsu refuses the connection.

### Account and item mapping

Each mapping setting takes a QuickBooks account or item ID (all digits) or its exact full name. The setup tab shows what each one resolved to and flags a wrong type. It also lists every account and item with its ID to copy.

| Setting on the card | Must be | Default |
| --- | --- | --- |
| Bank account for trust transfers into operating, and for payments in operating_bank mode | Bank | none |
| Default trust bank account | Bank | none |
| Other Current Liability account holding client trust balances | Other Current Liability | Client Trust Liability |
| Income account for a trust transfer to operating that pays no invoice | Income | Legal Fee Income |
| Item for time lines, flat fee lines, expense lines, adjustment lines, interest, and write-off credit memos (six settings) | Service or NonInventory | Legal Services, Flat Fee, Reimbursed Costs, Invoice Adjustment, Late Interest, and Write-Off |
| Expense, Other Expense, Cost of Goods Sold, or Other Current Asset account for purchases mode | One of those four types | Client Costs Advanced |
| Bank or Credit Card account for purchases mode | Bank or Credit Card | none |

### Other settings

| Setting on the card | Default |
| --- | --- |
| Which QuickBooks Online API the connection uses | sandbox |
| Records dated before this (YYYY-MM-DD) never sync | empty, meaning the day QuickBooks was first connected |
| Where client payments land in QuickBooks | Undeposited Funds |
| Whether expenses also post as purchases | no; expenses reach QuickBooks only as invoice lines |
| Hour (UTC) the nightly reconcile starts | 8, which is 2 or 3 a.m. Central |
| Waits between retries of a retryable fault | `1m,5m,30m,2h,6h` |
| How often new exceptions are gathered into one sync problem alert (minutes) | 15 |

The module reaches `quickbooks.api.intuit.com`, `sandbox-quickbooks.api.intuit.com`, `oauth.platform.intuit.com` for sign-in tokens, and `developer.api.intuit.com` to revoke them on disconnect, all on port 443. The Intuit sign-in page opens in the admin's own browser.

## When something fails

Open **QuickBooks** and its **Exceptions** list.

- **Failed** rows show QuickBooks' error text and the attempts made. Network faults retry by themselves on the schedule in settings before they land here. **Retry** sends a failed row again.
- **Drift** means someone changed or deleted the entry inside QuickBooks. Pick **Re-push** to put Togavsu's version back; if the QuickBooks version should stand, **Acknowledge** keeps it and stays quiet until the Togavsu record changes.
- **Sync now** runs the whole nightly reconcile at once.

New exceptions reach admins and accountants as one **QuickBooks sync problem** notification at most every 15 minutes, by email too unless a person turned email off. A lost connection alerts at once. Admins get a reminder 14 days before the QuickBooks sign-in expires.

Each night the reconcile also compares every trust account in QuickBooks with the Togavsu ledger and turns any entry that doesn't match into a drift exception naming the account and the difference.

**Disconnect** signs the module out of QuickBooks and keeps the sync history.

## API and tests

Every action on a QuickBooks screen is also a JSON endpoint under `/m/quickbooks/api/`, all listed in `/m/quickbooks/api/openapi.json`. A call runs with the role of the user whose context token it sends in `X-Togavsu-Context-Token`. Connecting still needs an admin at Intuit's sign-in page, through the one-use `connect_url` the setup endpoint returns.

```
gofmt -l .
go vet ./...
TOGAVSU_TEST_DATABASE_URL=postgres://postgres:pg@127.0.0.1:5432/togavsu_quickbooks?sslmode=disable go test -race ./...
docker build -t togavsu-quickbooks .
```

Tests talk to an in-memory QuickBooks in `qbo/fake` and don't call Intuit. Point `TOGAVSU_TEST_DATABASE_URL` at a throwaway database: the tests drop and recreate its `core` and `mod_quickbooks` schemas. Unset, the database tests skip on your machine and fail in CI. The coretest suites in `acceptance/` need `TOGAVSU_TEST_DATABASE_URL` to be a Postgres superuser URL; the [module kit's testing section](https://github.com/CharitonMedia/togavsu/blob/main/docs/modules/MODULE-KIT.md#testing-with-coretest) has the details.

`quickbooks package -key signing.key -out quickbooks.signed.json` writes the signed package; the [module kit](https://github.com/CharitonMedia/togavsu/blob/main/docs/modules/MODULE-KIT.md#cmdtogavsu-module) covers the key file.

A useful bug report on the [issue tracker](https://github.com/CharitonMedia/togavsu-quickbooks/issues) gives the module version and the exception text from the **Exceptions** list. Leave the Intuit client secret out of it. A bug that leaks that secret, or a walled matter's records, is a security report for the private channel in Togavsu's [SECURITY.md](https://github.com/CharitonMedia/togavsu/blob/main/SECURITY.md).
