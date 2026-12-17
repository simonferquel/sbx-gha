// Package e2e holds the end-to-end test of sbx-gha: it runs the controller binary against a private
// GitHub repository and the Docker cloud sandbox service, and checks that real jobs run on sandbox runners.
// The tests have the build tag e2e; see docs/development.md.
package e2e
