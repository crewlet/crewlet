// Package appgate keeps the engine free of the third-party apps it works with.
//
// # An integration is a module, and the engine names none
//
// An integration is a module that anyone can write ([github.com/crewlet/crewlet/internal/module]),
// the project's own included. What the engine does for one of them by name is a
// door that no other module has: a feature that works for GitHub and for nobody
// else, or a form with a field that only one app fills in. So the engine holds
// what every module can use, and what is one app's alone stands in its module.
//
// # The names that are there still
//
// The integrations were built into the engine first and move out one by one
// (#3722). named records, per file, the apps it named when this gate arrived. A
// file that names one it did not is refused, and so is an entry for a name that
// is gone: the inventory only shrinks, and is empty once the last app has moved.
// A file that is split or renamed takes its entry along.
//
// An app's own packages may name it and are not read (own). They go with it.
//
// # What counts as a name
//
// The words of the code: identifiers and texts, in Go and in the dashboard's
// source, read word by word, so that `KindGitHub`, `github_app` and "Google Ads"
// are found and `export` is not Expo. A comment does not count, since it does
// nothing for anybody, and neither do tests and the packages that serve them:
// an app is as good an example there as any.
//
// Some words that hold an app's name mean something else and count nowhere
// (elsewhere): the address of a repository, `.github/` in a checkout, GitHub
// Copilot, which is a harness.
//
// # The names that stay
//
// A file may have another reason to name an app: the cloud that serves a harness its
// model, the shape of a credential, the English word slack. Those stand in stays, by
// that reason. It is one to weigh in review, since what such a file says of the app
// from then on is not looked at.
//
// The package is test-only: this file is its documentation and the gate is its
// tests.
package appgate
