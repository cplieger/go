package toast

// Switches are one kind's two switches in Custom. A member of a FoldWindow
// fold or of a digest has no surface of its own: it is included when either
// switch is on, and its fold's or digest's own switches decide where it
// shows. Settings shows such a member one Include switch, which saves both.
type Switches struct{ InApp, Browser bool }
