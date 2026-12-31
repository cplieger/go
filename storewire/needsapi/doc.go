// Package needsapi is what stands behind an app's list "What waits for you": what is
// wrong, and what somebody has to decide.
//
// The app works out anew at each reading what waits, and nothing of that is stored here.
// Stored is what people did with it: a mute, which holds for everybody until something
// new happens, and when each person has last seen the list.
package needsapi
