package intake

import (
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

// A repeating file control names its row, as the public forms renderer does.
// Keep the file reference inside that row's answer, preserving the row identity.
func fileField(fields []forms.Field, path string) (forms.Field, bool) {
	for _, f := range fields {
		if f.ID == path {
			return f, f.Type == forms.TypeFile
		}
		if f.Type == forms.TypeRepeating && strings.HasPrefix(path, f.ID+"[") {
			_, rest, ok := fileRowPath(path, f.ID)
			if ok {
				return fileField(f.Fields, rest)
			}
		}
	}
	return forms.Field{}, false
}
func fileRowPath(path, id string) (int, string, bool) {
	suffix := strings.TrimPrefix(path, id+"[")
	index, rest, ok := strings.Cut(suffix, "].")
	if !ok {
		return zero, "", false
	}
	i, err := strconv.Atoi(index)
	return i, rest, err == nil && i >= zero
}
func definitionFields(def forms.Form) []forms.Field {
	out := []forms.Field{}
	for _, t := range def.Tracks {
		for _, sc := range t.Screens {
			out = append(out, sc.Fields...)
		}
	}
	return out
}
func updateFileAnswer(fields []forms.Field, answers forms.Answers, path, value string) (string, forms.Answer, error) {
	for _, f := range fields {
		if f.ID == path && f.Type == forms.TypeFile {
			return f.ID, forms.Answer{Value: value}, nil
		}
		if f.Type == forms.TypeRepeating && strings.HasPrefix(path, f.ID+"[") {
			index, rest, ok := fileRowPath(path, f.ID)
			rows := answers.Get(f.ID).RowsValue()
			if !ok || index >= len(rows) {
				return "", forms.Answer{}, unprocessable("Save this row before adding a document, then choose the document again.", nil)
			}
			child, answer, err := updateFileAnswer(f.Fields, forms.Answers(rows[index]), rest, value)
			if err != nil {
				return "", forms.Answer{}, err
			}
			rows[index][child] = answer
			return f.ID, forms.Answer{Value: rows}, nil
		}
	}
	return "", forms.Answer{}, unprocessable("Choose a document question from this questionnaire.", nil)
}
func fileAnswerValue(fields []forms.Field, answers forms.Answers, path string) string {
	for _, f := range fields {
		if f.ID == path && f.Type == forms.TypeFile {
			return answers.Get(f.ID).StringValue()
		}
		if f.Type == forms.TypeRepeating && strings.HasPrefix(path, f.ID+"[") {
			index, rest, ok := fileRowPath(path, f.ID)
			rows := answers.Get(f.ID).RowsValue()
			if ok && index < len(rows) {
				return fileAnswerValue(f.Fields, forms.Answers(rows[index]), rest)
			}
		}
	}
	return ""
}

type displayedFile struct{ ID, Ref string }

func displayedFiles(fields []forms.Field, answers forms.Answers, prefix string) []displayedFile {
	out := []displayedFile{}
	for _, f := range fields {
		name := prefix + f.ID
		if f.Type == forms.TypeFile {
			out = append(out, displayedFile{name, answers.Get(f.ID).StringValue()})
		}
		if f.Type == forms.TypeRepeating {
			for i, row := range answers.Get(f.ID).RowsValue() {
				out = append(out, displayedFiles(f.Fields, forms.Answers(row), name+"["+strconv.Itoa(i)+"].")...)
			}
		}
	}
	return out
}
