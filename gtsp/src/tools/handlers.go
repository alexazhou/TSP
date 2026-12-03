package tools

import (
	"gTSP/src/api"
)

// RegisterAll registers all file system, search, and process handlers to the dispatcher.
// Every input schema is compiled here; a schema that fails to compile (or a broken
// x-gtsp-strict-integer configuration) is reported to the caller so that startup
// fails instead of silently skipping validation.
func RegisterAll(d *api.Dispatcher) error {
	registrations := []struct {
		name    string
		handler api.HandlerFunc
		schema  api.ToolDefinition
	}{
		{"list_dir", ListDirHandler, ListDirSchema},
		{"read_file", ReadFileHandler, ReadFileSchema},
		{"read_image", ReadImageHandler, ReadImageSchema},
		{"write_file", WriteFileHandler, WriteFileSchema},
		{"execute_bash", ExecuteBashHandler, ExecuteBashSchema},
		{"edit", EditHandler, EditSchema},
		{"grep_search", GrepSearchHandler, GrepSearchSchema},
		{"glob", GlobHandler, GlobSchema},
		{"process_output", ProcessOutputHandler, ProcessOutputSchema},
		{"process_stop", ProcessStopHandler, ProcessStopSchema},
		{"process_list", ProcessListHandler, ProcessListSchema},
	}

	for _, registration := range registrations {
		if err := d.RegisterWithSchema(registration.name, registration.handler, registration.schema); err != nil {
			return err
		}
	}
	return nil
}
