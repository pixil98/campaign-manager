// Package command reads campaign-manager's settings from the environment,
// builds the store, the campaign service and the website, and runs the
// website and the cleanup pass until the context ends.
//
// It is the composition root: it may depend on every package in the module.
package command
