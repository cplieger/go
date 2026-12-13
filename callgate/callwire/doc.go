// Package callwire answers callgate's refusals to an API's clients through
// httpwire: Adapter for each table whose rows call an upstream, and Owner
// for each such row's Owners. callgate's own package links no httpwire, so
// a program that serves no API never links an API server.
package callwire
