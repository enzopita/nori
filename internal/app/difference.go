package app

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
)

// Difference is a field that two revisions of an app do not have in the same way.
type Difference struct {
	Field string // as the document names it, such as variables.LEVEL
	// Before and After are what each one has there, as in JSON, or nil in the one that
	// does not have it.
	Before, After any
}

// Compare says what is different in a later document, by field. It compares what each
// one says in JSON, so it knows every option, also a new one. A list is one value: the
// order of its items can matter, and only the option knows.
func (d Document) Compare(later Document) ([]Difference, error) {
	before, err := fieldsOf(d)
	if err != nil {
		return nil, err
	}
	after, err := fieldsOf(later)
	if err != nil {
		return nil, err
	}
	names := maps.Clone(before)
	maps.Copy(names, after)
	differences := []Difference{}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if !reflect.DeepEqual(before[name], after[name]) {
			differences = append(differences, Difference{name, before[name], after[name]})
		}
	}
	return differences, nil
}

// fieldsOf returns every value of a document that is not an object, by where it is.
func fieldsOf(document Document) (map[string]any, error) {
	written, err := json.Marshal(document)
	if err != nil {
		return nil, err
	}
	reader := json.NewDecoder(bytes.NewReader(written))
	reader.UseNumber() // a float64 cannot hold every number of bytes
	var root map[string]any
	if err := reader.Decode(&root); err != nil {
		return nil, err
	}
	fields := map[string]any{}
	collectFields(fields, "", root)
	return fields, nil
}

func collectFields(fields map[string]any, prefix string, object map[string]any) {
	for name, value := range object {
		if inner, ok := value.(map[string]any); ok {
			collectFields(fields, prefix+name+".", inner)
			continue
		}
		fields[prefix+name] = value
	}
}
