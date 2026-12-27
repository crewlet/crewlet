package emaildomain

// MaxRecordBytes is the largest record this domain publishes: 384 KiB, measured
// ([TestTheLargestRecordFitsWhatTheLogAdmits]). The largest is an email to a hundred
// agents, as many as one may be written to (RFC 5321, section 4.5.3.1.8): a row for each,
// 353 KB with every word at its longest. The log's gate reserve is sized by this, and at
// 384 KiB it stays under a sixteenth of even the smallest log.
const MaxRecordBytes = 384 << 10
