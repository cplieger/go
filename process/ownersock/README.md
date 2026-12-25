# ownersock

A socket file only the app's own user can use, for commands to the running app. Use it through `process/command`, which serves the app's calls on it; `process/health` asks an app without a port over it.

- The folder is made for the app's user alone (0700), the socket too (0600), and each end asks the kernel who the other is before a byte is read or written.
- **For a program of two halves,** such as one with all rights and one with none, `ListenFor` lets one other user in, by number, and `ClientOf` is that user's end: it demands that the app runs as the user you name. Offer there only what the weaker half may do. `command.ServeFor` serves an app's calls so.
- One app at a time has the socket. What a killed app left behind is replaced; anything that is no socket stays.
- It does not work as the user "nobody" (65534): the system shows that number for everybody it does not know.
- An app that runs foreign code as its own user must not open one: that code could use it.
