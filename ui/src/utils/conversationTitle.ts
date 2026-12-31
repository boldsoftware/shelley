// The slug a typed title renames a conversation to: lowercase, spaces and
// underscores as hyphens, only [a-z0-9-], at most 60 characters.
export function titleSlug(title: string): string {
  return title
    .toLowerCase()
    .replace(/[\s_]+/g, "-")
    .replace(/[^a-z0-9-]+/g, "")
    .replace(/-+/g, "-")
    .replace(/^-|-$/g, "")
    .slice(0, 60)
    .replace(/-$/g, "");
}
