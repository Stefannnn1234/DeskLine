# Privacy

DeskLine runs on your own computer or server. It has no cloud service, no accounts of its own, no analytics and no telemetry.

**Calls.** Audio passes between Google Voice and your phones through DeskLine as the call happens. DeskLine doesn't record it unless you press Record. Recordings are saved unencrypted in DeskLine's settings folder and stay there until you delete them. Anyone with the web page password can play them. Google handles the call under its own [privacy policy](https://policies.google.com/privacy).

**Your Google sign-in.** You sign in on Google's own page, in a real browser. DeskLine never sees or stores your password. The browser keeps you signed in through its profile, which stays in DeskLine's settings folder, so anyone who can read that folder can use your Google account.

**What it stores.**

- Settings, and the passwords your phones and FreePBX connect with
- The addresses of connected phones
- A log that can include phone numbers and caller names from recent calls. On Windows it starts fresh each time the app starts. On a server it goes to the system journal.
- The recent calls list, which is only in memory and clears when DeskLine restarts

These are in `%AppData%\DeskLine` on Windows and `/var/lib/deskline` on a server.

**Paired PCs.** The companion receives audio only while a phone is connected to it, over an encrypted connection. It can send the phone whatever the PC is playing on the device you picked. It keeps its pairing in `%AppData%\DeskLine Companion`. You can remove a PC on the DeskLine page at any time.

**On your network.** Audio and signalling between DeskLine and your phones aren't encrypted, as is usual for desk phones on a home or office network. The server's web page uses HTTPS and a password. DeskLine ignores connections from outside your local network or private VPN. Don't forward its ports to the internet.

**Removing everything.** On a server, run `sudo bash /opt/deskline/uninstall.sh`. On Windows, turn off "Start with Windows", quit DeskLine, then delete the program and its settings folder.
