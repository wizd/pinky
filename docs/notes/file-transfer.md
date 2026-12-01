# System file transfer

For a comparison with Maker browser transfers and desktop Pinky tools, see
[the file transfer guide (Chinese)](file-sync-guide.zh-CN.md).

`pinky-files` is a separate relay and Agent MCP server. The phone clients
are under Settings › File transfer. Both directions use the same format
for original file bytes and require an explicit choice on the phone.
The phone can use the transfer screen without starting a phone-control task.

## Run the foreground implementation

Build the relay and MCP binary from the repository root:

```sh
go build -o pinky-files ./cmd/pinky-files
./pinky-files init -url https://files.example.com -dir enrollments
./pinky-files serve -data relay-data -pairs enrollments/relay.json
```

Point the HTTPS reverse proxy at `127.0.0.1:8472`, with streaming requests
and responses enabled and body limits appropriate for the expected files.
Alternatively, pass `-listen`, `-cert` and `-key` to serve TLS directly. A
phone needs a reachable HTTPS address with a certificate it trusts.
Use a private directory and one relay process per state directory.

Provisioning writes three files. Give `relay.json` to the relay,
`agent.json` to the Agent host, and import `phone.json` in the phone's
transfer screen. The two enrollments are private credentials. Transfer
them out of band, keep the copies private, and remove the copy of
`phone.json` from the phone's import folder afterwards. Keep the relay
host separate from the enrollment keys if the relay operator must not be
able to read files. Remove a pair from `relay.json` and restart the relay
to revoke it. Generate a fresh pair to replace it. Each enrollment is
for one phone and one Agent client.

Configure the Agent's stdio MCP server with an absolute path to
`pinky-files` and the arguments `mcp -enrollment /path/to/agent.json`.
Use `phone_file_send` with a file path on that Agent host. On the phone,
refresh the transfer screen. On iPhone, choose **Receive file** and
**Save in Pinky** to keep the original under Files › On My iPhone › Pinky.
For a video, choose **Save video to Photos** to add it to the system
library. Pinky asks only for permission to add to the library. Once
Photos confirms the save, the sender receives `delivery.location=ios-photos`.
If sending the receipt fails, **Confirm delivery** retries it without
adding another copy. On Android, a received file appears under
Downloads › Pinky. The phone can export another copy through the
system document picker.

For the other direction, call `phone_file_request`, refresh the phone,
and choose an original in the system selector, or use **Send a file**
to start from the phone. Use `phone_file_list` to find the transfer and
`phone_file_receive` to save it to a new absolute path on the Agent
host. The receive directory must support hard links for atomic,
no-overwrite publication. `phone_file_status` reports whether the
recipient has acknowledged its saved copy. On Android build the
transfer library along with the APK using `scripts/androidcore.sh`.
On iPhone it builds into the existing archive with `ios/build.sh`.

## Storage and boundaries

The relay stores encrypted bytes and encrypted file metadata. The
endpoints have the AES-256 key and separate relay credentials. File
records authenticate the transfer, direction and block index. The
recipient checks the original size and SHA-256 before publishing the
file, and sends an encrypted receipt naming the published copy. The
relay removes encrypted bytes after acknowledgement, cancellation or
expiration. The foreground implementation caps each file at 1 GiB
and each pair at 16 transfer records per 24-hour retention window.

This implementation uses one transfer per file. The separate stdio
server can be run where a local or remote Agent actually has access
to the bytes. OS-managed background transfer, automatic wake-up and
byte-level resume are follow-up work. Interrupted uploads can be
started again against the same waiting transfer. The relay's
filesystem is the first storage backend. System document providers
and Android vendor variants still need device acceptance testing.

## VCorp cloud pilot

Use `pinky-files init -vcorp` to prepare a phone pair identified by the
`pair` field returned in its enrollments. This pair uses a phone
credential and VCorp task grants. Start the relay with
`serve -vcorp-issuer /path/to/issuer-public.pem`. The VCorp broker
holds the matching Ed25519 private key and a copy of the pair key.
The relay stores only the phone credential hash and verifies signed
Agent grants. Phone transfers started by VCorp include the task ID
on the phone screen.

VCorp grants identify a single pair and task scope and expire in five
minutes. The broker issues the same job key across continuations of
the same task. The phone derives that key from its pair key and the
transfer scope. Both endpoints derive individual keys for each
transfer. The relay does not receive encryption keys.

See `docs/PINKY-FILES.md` in the `opus-video-maker` checkout for
provisioning, sandbox image build instructions and the capability
contract test. In the managed Compose deployment, the owner issues
and revokes the phone's file credential on Maker's connected devices
page. The relay reads the public-only registry on requests so changes
take effect without a restart. Once registered, receipt and return
take place directly from the phone with the desktop offline.

The Android 15 x86_64 emulator passed a foreground ZIP round trip using
the stdio MCP client, the relay, and the actual Android system picker.
The ZIP appeared in Downloads › Pinky and the picker could select it
for the return trip. Both copies matched the source SHA-256. The
emulator reached a loopback test relay through `adb reverse`. An unsigned
iPhone device build succeeded. Signed installation and iPhone device
acceptance are pending.
