// AI access mailbox choosers (Settings and the page that lets an app in):
// while "All mailboxes" is ticked the mailboxes under it are off, so none
// looks chosen when every one is. The page renders them that way; this
// turns them on and off as the box changes.
document.addEventListener("change", function (event) {
  var all = event.target
  if (!all || !all.matches || !all.matches("[data-mcp-mailbox-all]")) return
  var chooser = all.closest("[data-mcp-mailboxes]")
  if (!chooser) return
  chooser.querySelectorAll("[data-mcp-mailbox]").forEach(function (box) {
    box.disabled = all.checked
  })
})
