/** Join a remote POSIX directory and a child name. */
export function joinPath(dir: string, name: string): string {
  if (!name) return dir || '/'
  if (name.startsWith('/')) return name
  if (!dir) return name
  if (dir === '/') return `/${name}`
  return `${dir.replace(/\/+$/, '')}/${name}`
}

/** Split an absolute path into breadcrumb segments: "/" → [], "/a/b" → ["a","b"]. */
export function pathSegments(path: string): string[] {
  return path.split('/').filter(Boolean)
}

/** Format an SFTP mtime (Unix seconds, or ms if suspiciously large). */
export function formatMtime(mtime: number | undefined): string {
  if (!mtime || !Number.isFinite(mtime)) return '—'
  const ms = mtime > 1e12 ? mtime : mtime * 1000
  const d = new Date(ms)
  if (Number.isNaN(d.getTime())) return '—'
  const now = new Date()
  const sameYear = d.getFullYear() === now.getFullYear()
  const pad = (n: number) => String(n).padStart(2, '0')
  const date = `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
  const time = `${pad(d.getHours())}:${pad(d.getMinutes())}`
  return sameYear ? `${date} ${time}` : `${d.getFullYear()}-${date}`
}

/** Whether a remote entry can be downloaded as a plain file. */
export function canDownloadEntry(entry: { is_dir: boolean; is_symlink?: boolean }): boolean {
  return !entry.is_dir
}
