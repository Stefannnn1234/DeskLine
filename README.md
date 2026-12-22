# DeskLine

Use your Google Voice number on real desk phones.

DeskLine connects Google Voice to **FreePBX** or straight to **SIP phones** such as Yealinks. When someone calls your Google Voice number, your desk phones ring. When you dial on a desk phone, the call goes out from your Google Voice number.

![The DeskLine web page](docs/screenshot.png)

> [!WARNING]
> **DeskLine can't call 911 or other emergency numbers**, because Google Voice can't. Keep another phone for that.

> [!IMPORTANT]
> This isn't an official Google product. It works by operating the Google Voice web page for you, which Google may consider against its terms. Read the [disclaimer](DISCLAIMER.md) before you use it with an account you care about.

## What it does

- Rings every connected phone and shows who's calling
- Places calls from your Google Voice number
- Handles the keypad ("press 1 for..."), hold and hang up from either end
- Sends the caller to Google Voice voicemail when you decline or don't answer
- Is set up from a web page, including the Google sign-in

It handles one call at a time, in normal phone quality.

## Which version do I need?

| You have | Use |
| --- | --- |
| A FreePBX server on Ubuntu or Debian | [Server version](#server-version-with-freepbx) |
| Desk phones and a Windows PC that stays on | [Windows version](#windows-version) |
| FreePBX somewhere else and a Windows PC | Windows version, then its **FreePBX** section |

## Server version with FreePBX

You need a 64-bit Intel or AMD server with about 1 GB of free memory for the browser. DeskLine can share a server with FreePBX.

### 1. Install

This is the only part that uses the terminal. Download [deskline-server.tar.gz](../../raw/main/downloads/deskline-server.tar.gz) and copy it to the server, then run:

```bash
tar xzf deskline-server.tar.gz
sudo bash deskline-server/install.sh
```

At the end it shows a web address and a password.

### 2. Sign in to Google Voice

1. Open the address, which looks like `https://192.168.1.20:47616`, on any computer on your network. Your browser warns about the certificate because the server made its own. Choose **Advanced**, then continue.
2. Press **Show the browser** and sign in to the Google account that has your Voice number.
3. The label changes to **Signed in**.
4. In Google Voice's own settings, under **Calls**, make sure **Web** is on under My devices and **Do not disturb** is off. Without this, Google doesn't send calls to the browser.

### 3. Connect FreePBX

The **FreePBX** section of the page lists every value to enter, each with a Copy button. In short:

1. Add a **chan_pjsip trunk** with those values.
2. Add an **inbound route** for DID `8000` that goes to your extension or ring group.
3. Add an **outbound route** that uses the trunk, with the dial patterns shown on the page. `XXXX` is for DeskLine's own short codes.
4. Press **Apply Config**.

The label changes to **Connected**. Your phones stay on FreePBX exactly as they are.

**Don't route emergency calls to this trunk.**

### Updating and removing

To update, download the new version and run `install.sh` again. Your settings and sign-in are kept. To remove everything, run `sudo bash /opt/deskline/uninstall.sh`.

## Windows version

You need Windows 10 or 11 and Google Chrome or Microsoft Edge.

1. Download [DeskLine.exe](../../raw/main/downloads/DeskLine.exe), put it somewhere permanent and open it. Windows may say it doesn't recognize the app, because it isn't signed. Choose **More info → Run anyway**.
2. When Windows Firewall asks, allow DeskLine on **private networks**. Without this, phones can't connect.
3. Follow the steps under **Google Voice** in the app. You add a small browser extension once, then sign in.
4. Under **Desk phones**, open a phone's settings and enter them on the phone's own web page.

**On a Yealink:** press OK on the phone to see its IP address and open that address in a browser. Go to **Account → Register**, turn the line on, enter the values and press Confirm. A second-hand phone may still have its old owner's setup, so do a factory reset first: hold OK for about 10 seconds.

Press **Ring test** to check. The phones should ring, and when you pick up you should hear yourself.

Keep the PC on and the Google Voice window open. You can minimize it.

## If something doesn't work

| Problem | Try |
| --- | --- |
| Calls don't come through | Open **Calls not working?** on the web page. It finds where they stop. |
| FreePBX says "Not connected" | Check the secret and port. If FreePBX's firewall is on, add your network as Trusted. |
| The web page doesn't open | Use `https://`, not `http://`. In FreePBX, go to **Connectivity → Firewall** and add your network as Trusted. |
| Google Voice says "Not connected" on the server | Press **Restart the browser** and wait a minute. |
| A phone stays offline | Check the server address, port and password. On Windows, check the firewall. |
| Phones ring but there's no sound | Turn on the PCMU (G.711 µ-law) codec on the phone or trunk. |
| Calls stopped working after Google changed its page | Open the log under Settings and [open an issue](../../issues). Remove phone numbers first. |
| You forgot the web page password | On the server: `sudo -u deskline /opt/deskline/deskline -data /var/lib/deskline -new-password`, then `sudo systemctl restart deskline` |

Dial `4343` for an echo test: you should hear yourself. It checks the sound between your phone and DeskLine without using Google Voice.

## How it works

```mermaid
flowchart LR
  C[Caller] <--> G[Google Voice web page]
  G <-->|browser extension| D[DeskLine]
  D <-->|SIP trunk| F[FreePBX]
  F <--> P1[Desk phones]
  D <-->|or directly| P2[Desk phones]
```

DeskLine is a small SIP server. A browser extension hands it the call audio from the Google Voice page and presses Answer, Call and End for you. On a server, the browser runs on a virtual screen that you can see from the web page.

| Port | Used for |
| --- | --- |
| UDP 5070 (server) or 5060 (Windows) | Phones and FreePBX |
| UDP 40000-41000 | Call audio |
| TCP 47616 (server) | Web page |
| TCP 47615, this computer only | Browser extension |

DeskLine only accepts connections from your local network or a private VPN. Don't forward these ports to the internet.

## Building it yourself

You need [Go](https://go.dev/dl/) 1.27 or later. There are no other dependencies.

```bash
go test ./...
go build -o deskline .
GOOS=windows go build -ldflags "-H windowsgui -s -w" -o DeskLine.exe .
```

If Google changes its page, the selectors to update are at the top of `extension/page.js`. `crx/deskline.crx` is the packed extension for the server version. Its signing key isn't in this repo, so a fork needs its own key and extension ID.

## Legal

- [MIT License](LICENSE)
- [Disclaimer](DISCLAIMER.md): emergency calls, Google's terms and trademarks
- [Privacy](PRIVACY.md)
- [Third-party notices](THIRD_PARTY_NOTICES.md)
