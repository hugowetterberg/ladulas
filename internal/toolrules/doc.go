// Package toolrules holds the rules for tool-use and secret-resolution
// requests (decision BC): the rule types, glob, argv and where matching,
// deny-wins evaluation, expiry, and proposing a rule from a request.
//
// It is docat's rule engine, ported rather than imported, because the two
// engines in one program disagree on purpose. A signing request is decided by
// a hand-edited policy that no surface may write, and remembered only as a
// timed grant; a standing rule that auto-approves a signature is the thing
// Ladulås exists to prevent. A tool request is decided by rules written from
// a front end with the request in front of you, because `gh pr view` asked
// for fifty times is answered by a rule and not by fifty prompts. So the
// rules are per kind, and so is who may write them: these are written by the
// desktop application and the terminal through the control socket, and never
// from a phone.
//
// What carried over unchanged is docat's semantics: a rule is a match and
// either a class or an effect; deny wins over allow regardless of order; an
// expired rule is skipped; a glob that does not compile fails the whole
// evaluation rather than being skipped, because guessing which way a broken
// rule would have decided is not the engine's to do; and a match that names a
// command line but no env file reaches command runs only, so a rule about
// running a command cannot decide whether its secrets are handed over.
// docat's chat kind did not come: room joins stay docat's until rooms are
// rebuilt on projects.
//
// The match, argv, where and propose code is from github.com/ttab/docat's
// internal/rules, copyright 2026 TT Nyhetsbyrån AB, under the MIT licence;
// the notice is in NOTICE.
package toolrules
