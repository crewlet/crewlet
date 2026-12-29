package mailread

// headWords are the words that mail programs begin the header lines of an earlier message with, by
// what the line says. Behind those of Outlook, Gmail and Apple Mail in the languages that they are
// most used in stand those of Thunderbird and Roundcube in nearly all of theirs. A word that begins
// other lines in a language that many write is left out, such as the Latvian No.
var headWords = map[string]string{
	"from": `from von de da van från fra lähettäjä od от kimden gönderen 发件人 寄件者 差出人 a-berzh afsender afzender
		avsender daripada eus expeditor expéditeur feladó frá frå gönderici gửi kimdan kimdən mittente nga
		nork oddi odesílatel pengirim remitent remitente richin saatja sendanto seolaí siuntėjas từ vun wot
		wót αποστολέας από ад від кімнен од хэнээс шаље ուղարկող ումից מאת ارسال از استوونکی المرسل دىن لە
		مِن प्रेषक भेजने প্রেরক ਵੱਲੋਂ அனுப்புனர் ಇಂದ වෙතින් จาก ผู้ส่ง გამგზავნი ვინ ካብ អ្នកផ្ញើ 從 発信者 보낸`,
	"date": `sent date gesendet datum envoyé enviado enviada fecha data inviato verzonden skickat sendt dato
		lähetetty päivämäärä wysłano odesláno отправлено дата gönderildi tarih 发送时间 日期 寄件日期 送信日時 日付 azemz
		ceann-là dagsetning datums datë dată deiz deiziad dyddiad dáta dátum däts dîrok kuupäev ngày päiväys
		tanggal tarikh tarix ημερομηνία датум күні огноо ամսաթիվ ամսաթիւ תאריך التاريخ بەروار تاريخ تاریخ
		نېټه چېسلا तारिख तारीख दिनांक তারিখ ਮਿਤੀ தேதி ದಿನಾಂಕ തീയതി දිනය วันที่ თარიღი ዕለት កាលបរិច្ឆេត 날짜`,
	"to": `to an à para a aan till til vastaanottaja do komu кому kime 收件人 收件者 宛先 alıcı chuig címzett
		către derbyniwr destinataire destinatar destinatari destinatario gavėjas kepada kimga kimə modtager
		mottagare mottaker người oan ontvanger penerima për qabul ricevanto saaja za đến παραλήπτης προς да
		до за каму кімге прима примач хэнд ում ստացող אל إلى المستقبل به بۆ ترلاسه غا ګيرينده पाने प्रती
		प्रापक প্রাপক ਵੱਲ பெறுனர் ಗೆ වෙත ถึง ผู้รับ ვის ናብ អ្នកទទួល 到 받는`,
	"subject": `subject betreff objet asunto assunto oggetto onderwerp ämne emne aihe temat předmět тема konu 主题 主旨
		件名 asentel assumpte asuntu cuspair danvez efni evni gaia judul mavzu mijar mövzu naslov pealkiri
		predmet pwnc subiect subjecto subjek subjekt subxhect sujed sujet taqikil teema tema temats titill
		tiêu tárgy tēma underwerp zadeva ábhair ábhar ûnderwerp θέμα гарчиг заглавие наслов тақырыбы тэма
		վերնագիր נושא الموضوع تىما مضمون موضوع ناونیشان विशय विषय বিষয় ਵਿਸ਼ਾ தலைப்பு ವಿಷಯ വിഷയം මාතෘකාව
		หัวจดหมาย หัวเรื่อง თემა სათაური ዋኒን ចំណងជើង 제목`,
}
