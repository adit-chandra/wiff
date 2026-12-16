import { readFileSync } from "node:fs"
import { DiffHunksRenderer, processFile } from "@pierre/diffs"

// Keep the two outputs on the same layout. Return text and colors, never
// HTML or terminal escapes. Wiff still owns escaping and patch metadata.
function tokens(node, changed = false, style = "") {
  if (node.type === "text") {
    return [{
      text: node.value === "\n" ? "" : node.value,
      light: style.match(/--diffs-token-light:#([0-9a-f]{6})/i)?.[1],
      dark: style.match(/--diffs-token-dark:#([0-9a-f]{6})/i)?.[1],
      changed,
    }]
  }
  const props = node.properties
  return node.children.flatMap(child =>
    tokens(child, changed || "data-diff-span" in props, props.style ?? style))
}

async function render({file, diff}) {
  // Wiff stores ordinary unified file headers together on one line.
  if (file.startsWith("--- ")) file = file.replace(" → +++ ", "\n+++ ")
  // Git's mnemonicPrefix uses i/w, c/i, etc. Pierre expects a/b.
  file = file.replace(/^diff --git ("?)[ciwo12]\/(.+?) ("?)[ciwo12]\//, "diff --git $1a/$2 $3b/")
  const patch = processFile(file + "\n" + diff, {throwOnError: true, disableLineMatching: true})
  const renderer = new DiffHunksRenderer({
    diffStyle: "unified",
    disableFileHeader: true,
    theme: {light: "github-light", dark: "github-dark"},
    lineDiffType: "word-alt",
  })
  try {
    const {columns} = await renderer.asyncRender(patch)
    const rows = []
    for (const {content} of columns.unified) {
      const props = content.properties
      const line = props["data-line"]
      if (line == null) continue
      const type = props["data-line-type"]
      const sign = type === "change-addition" ? "+" : type === "change-deletion" ? "-" : " "
      rows.push({
        old: sign === "-" ? line : props["data-alt-line"],
        new: sign === "-" ? undefined : line,
        sign,
        tokens: tokens(content),
      })
    }
    const {name, prevName} = patch
    return {name: prevName && prevName !== name ? prevName + " → " + name : name, rows}
  } finally {
    renderer.cleanUp()
  }
}

const views = {}
for (const hunk of JSON.parse(readFileSync(0, "utf8"))) {
  try {
    views[hunk.id] = await render(hunk)
  } catch {
    // Unsupported patches fall back independently to the original lines.
  }
}
process.stdout.write(JSON.stringify(views))
