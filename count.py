# counts each request at the place it is sent, by the kind of read
p='internal/queue/jetstream/domainlog.go'; s=open(p).read()
for a,kind in (("\t\t\treturn l.stream.GetMsg(ctx, seq)\n",'position'),("\t\t\treturn l.stream.GetLastMsgForSubject(ctx, subject)\n",'last')):
    assert s.count(a)==1,a
    s=s.replace(a,"\t\t\tzzAsked(l.q, \"%s\")\n"%kind+a)
s+='''
var zzStart = time.Now()

func zzAsked(q *Queue, kind string) {
	who := "member"
	if q.link.pace > 0 {
		who = "external"
	}
	fmt.Printf("ZZASK %s %s %.2f\\n", who, kind, time.Since(zzStart).Seconds())
}
'''
open(p,'w').write(s)
