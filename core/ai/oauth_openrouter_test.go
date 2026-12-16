package ai

type oauthTestBody struct{ read func([]byte) (int, error) }

func (b *oauthTestBody) Read(p []byte) (int, error) { return b.read(p) }
func (b *oauthTestBody) Close() error               { return nil }
