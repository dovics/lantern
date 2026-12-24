// Copies the Vite build output (web/dist) into internal/web/dist so that
// `go:embed all:dist` picks it up when building the Go binary.
import { cpSync, existsSync, mkdirSync, rmSync } from 'node:fs'
import { readdir } from 'node:fs/promises'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))
const src = resolve(here, '..', 'dist')
const dest = resolve(here, '..', '..', 'internal', 'web', 'dist')

if (!existsSync(src)) {
  console.error(`sync-embed: ${src} does not exist; run vite build first`)
  process.exit(1)
}

mkdirSync(dest, { recursive: true })
// Keep the placeholder .gitkeep so the embed directive stays valid even if the
// build output is removed later; remove stale hashed assets from prior builds.
const existing = await readdir(dest)
for (const entry of existing) {
  if (entry === '.gitkeep') continue
  rmSync(resolve(dest, entry), { recursive: true, force: true })
}
cpSync(src, dest, { recursive: true })
console.log(`sync-embed: copied ${src} -> ${dest}`)
