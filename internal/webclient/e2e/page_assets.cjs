"use strict";

// The fixture serves only the page and its own flat script/stylesheet URLs.
// Derive them from the same HTML as the browser so new modules cannot drift.
const fs = require("node:fs");
const path = require("node:path");
const html = fs.readFileSync(path.join(__dirname, "..", "assets", "index.html"), "utf8");
const routes = new Set(["/web/"]);
for (const [, url] of html.matchAll(/<(?:script|link)\b[^>]*\b(?:src|href)=["'](\/web\/[a-z0-9_-]+\.(?:js|css))["']/gi)) {
  routes.add(url);
}
module.exports = pathname => routes.has(pathname);
