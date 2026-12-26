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
a="\tbytes := l.largest\n"; assert s.count(a)==1; s=s.replace(a,"\tzzAsked(l.q, \"record-read\")\n"+a)
open(p,'w').write(s)
p='internal/jsapi/leader.go'; s=open(p).read()
a="\t_, err := askWith(ctx, b.l.conn, b.l.info, nil, timing, timing.Lookup, stated)\n"; assert s.count(a)==1
s=s.replace(a,"\tfmt.Println(\"ZZASK external question\")\n"+a+"\tfmt.Printf(\"ZZASK external answered %v\\n\", err == nil)\n")
a="\treply, err := ask(ctx, l.conn, l.msgGet, req,\n"; assert s.count(a)==1
s=s.replace(a,"\tif l.crossing > 0 {\n\t\tfmt.Println(\"ZZASK external letter-read\")\n\t}\n"+a)
open(p,'w').write(s)
p='internal/jsapi/listing.go'; s=open(p).read()
a="\t\treply, err := conn.RequestWithContext(ctx, subject, req)\n"; assert s.count(a)==1
s=s.replace(a,"\t\tif timing.Behind != nil {\n\t\t\tfmt.Println(\"ZZASK external letter\")\n\t\t}\n"+a)
open(p,'w').write(s)
