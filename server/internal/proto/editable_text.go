package proto

import "reflect"

// PlainAllowWithEditedText reports whether r is only an Allow with edited_text (plus an optional selected_sender,
// which callers still validate against the card's SenderOptions). Such an answer is valid only on a card whose
// EditableText says its asker can apply the edit; every other answer field would make it a different action.
func (r Resolution) PlainAllowWithEditedText() bool {
	if r.Allow == nil || !*r.Allow || r.EditedText == "" {
		return false
	}
	r.Allow, r.EditedText, r.SelectedSender = nil, "", ""
	return reflect.ValueOf(r).IsZero()
}
