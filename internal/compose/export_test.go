package compose

// Expand replaces the variables of a text, and returns the names of the ones without
// a value.
func Expand(text string, values map[string]string) (expanded string, missing []string, err error) {
	v := variables{given: values, secret: func(string, string) bool { return false }}
	found, err := v.expand(text)
	if err != nil {
		return "", nil, err
	}
	return found.Value(), found.names(missingPart), nil
}

// Words splits a command into words.
func Words(command string) ([]string, error) {
	split, err := literal(command).words()
	if err != nil {
		return nil, err
	}
	words := []string{}
	for _, word := range split {
		words = append(words, word.Value())
	}
	return words, nil
}
