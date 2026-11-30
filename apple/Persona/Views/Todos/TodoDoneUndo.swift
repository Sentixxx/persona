import SwiftUI

/// A to-do marked done, or open again, with Undo in the toast: the to-dos list's swipes and the calendar's tick
/// (#18857), so both say and undo it the same way.
@MainActor enum TodoDoneUndo {
    /// Changes the state at once. Undo waits for the first save so a late reply cannot undo the Undo.
    static func set(_ todo: TodoItem, done: Bool, store: TodoStore = .shared) {
        let write = store.toggleDone(todo, done: done)
        // The legacy leading swipe can clear a failed start (#3713). Reopening cannot restore its failure details.
        guard (todo.doneAt == nil) == done else { return }
        let id = todo.id
        let group = AppModel.shared.hub?.group
        AppModel.shared.toast = Toast(done ? String(localized: "Moved to Done") : String(localized: "To-do reopened"), style: .success,
                                      action: Toast.Action(title: String(localized: "Undo")) {
            Task {
                guard await write.value, AppModel.shared.hub?.group == group,
                      let current = TodoStore.shared.todo(id: id), (current.doneAt != nil) == done else { return }
                TodoStore.shared.toggleDone(current, done: !done)
            }
        }, duration: Theme.Motion.todoUndo)
    }
}
