// Package launch puts your own program between kiro-cli and its engine, a Node.js server, so that Node.js starts with
// flags kiro-cli does not pass.
//
// kiro-cli starts the Node.js that KIRO_KAS_NODE_PATH names. Your app adds [Config.Overlay] to kiro-cli's environment,
// which names your app's own program there. When that program starts and [Requested] says yes, it calls [Exec], which
// replaces it with the Node.js kiro-cli unpacked beside its engine.
//
// The flags go only to the Node.js that kiro-cli carries, in a version they were measured on ([Flags]). Any other one
// runs as kiro-cli would run it, and a [Fallback] says why.
//
// Nothing the launcher reads names a program: it runs the Node.js beside the engine in kiro-cli's own command and no
// other. No error and no [Fallback] holds a path.
package launch
