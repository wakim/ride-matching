// Package devauth issues and verifies the dev JWTs of http-api.md. In dev
// mode the panel trades a role/id for a 12 h HS256 token; the secret never
// reaches the browser.
package devauth
