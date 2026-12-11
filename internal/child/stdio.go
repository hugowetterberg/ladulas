package child

// AttachStdio is Attach on the process's own standard input and output,
// which is how a child started by ladulasd reaches it. Nothing else in the
// process may use them afterwards.
func AttachStdio(opts LinkOptions) (*Link, error) {
	in, out, err := takeStdio()
	if err != nil {
		return nil, err
	}

	return Attach(in, out, opts)
}
