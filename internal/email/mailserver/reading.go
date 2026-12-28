package mailserver

import (
	"context"
	"os"

	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/walled"
)

// Read says what stands in an email ([mailread.Read]). The email is the whole file, wherever
// that was read to. An error that is no [Broken] is nobody's no. Its context has to have an
// end, as that of [Server.Prove].
func (s *Server) Read(ctx context.Context, email *os.File) (mailread.Message, error) {
	var r reading
	if err := s.open(ctx, order{Job: JobReading}, email, new(place), r.hear); err != nil {
		return mailread.Message{}, err
	}
	return r.Message, nil
}

// hear waits for what the process has read.
func (r *reading) hear(ctx context.Context, ch *walled.Channel) error {
	if err := ch.Receive(ctx, r); err != nil {
		return err
	}
	if r.Validate() != nil {
		return lie("it gave a reading that there cannot be")
	}
	return nil
}

// read is a reading inside its process.
func read(ctx context.Context, ch *walled.Channel, do order) {
	if email, err := whole(ctx, ch, do.Size); err == nil {
		_ = ch.Send(ctx, mailread.Read(email))
	}
}
