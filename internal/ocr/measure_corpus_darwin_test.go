//go:build darwin && ocrmeasure

package ocr

import (
	"path/filepath"
)

// The text the measurement draws: UI text as phones show it, by language.

type corpusFont struct{ path, face string }

func pingFang() string {
	m, _ := filepath.Glob("/System/Library/AssetsV2/com_apple_MobileAsset_Font*/*/AssetData/PingFang.ttc")
	if len(m) == 0 {
		return "/System/Library/Fonts/PingFang.ttc"
	}
	return m[0]
}

var (
	fontSF         = corpusFont{"/System/Library/Fonts/SFNS.ttf", ""}
	fontAvenir     = corpusFont{"/System/Library/Fonts/Avenir Next.ttc", "Avenir Next Regular"}
	fontHelvetica  = corpusFont{"/System/Library/Fonts/Helvetica.ttc", "Helvetica"}
	fontArial      = corpusFont{"/System/Library/Fonts/Supplemental/Arial.ttf", ""}
	fontGo         = corpusFont{"go", ""}
	fontPingFangSC = corpusFont{pingFang(), "PingFang SC Regular"}
	fontPingFangTC = corpusFont{pingFang(), "PingFang TC Regular"}
	fontPingFangHK = corpusFont{pingFang(), "PingFang HK Regular"}
	fontHiraginoGB = corpusFont{"/System/Library/Fonts/Hiragino Sans GB.ttc", "Hiragino Sans GB W3"}
	fontHiraginoW3 = corpusFont{"/System/Library/Fonts/ヒラギノ角ゴシック W3.ttc", "Hiragino Sans W3"}
	fontHiraginoW6 = corpusFont{"/System/Library/Fonts/ヒラギノ角ゴシック W6.ttc", "Hiragino Sans W6"}
	fontMaru       = corpusFont{"/System/Library/Fonts/ヒラギノ丸ゴ ProN W4.ttc", "Hiragino Maru Gothic ProN W4"}
	fontSDGothic   = corpusFont{"/System/Library/Fonts/AppleSDGothicNeo.ttc", "Apple SD Gothic Neo Regular"}
	fontSDGothicB  = corpusFont{"/System/Library/Fonts/AppleSDGothicNeo.ttc", "Apple SD Gothic Neo Bold"}
	fontMyungjo    = corpusFont{"/System/Library/Fonts/Supplemental/AppleMyungjo.ttf", ""}
)

type corpusSet struct {
	cat   string // en, zh-Hans, zh-Hant, ja, ko, mix-zh, mix-ja, mix-ko
	fonts []corpusFont
	lines []string
}

var corpus = []corpusSet{
	{"en", []corpusFont{fontSF, fontHelvetica, fontAvenir, fontArial, fontGo}, []string{
		"Settings",
		"Wi-Fi",
		"Bluetooth",
		"Personal Hotspot",
		"Sounds & Haptics",
		"Display & Brightness",
		"Home Screen & App Library",
		"Privacy & Security",
		"Shared with You",
		"Recently Deleted",
		"Downloaded Music",
		"Shared",
		"Choose File, no file selected",
		"Improved Shared Albums",
		"Your order has shipped and will be delivered Monday",
		"Updated 2 minutes ago",
		"Delivered",
		"Read 9:41 AM",
		"Added to Reading List",
		"Did you mean: dedicated?",
		"Download failed. Tap to retry.",
		"Edited by David",
		"Hidden Album",
		"Saved to Downloads",
		"Find My iPhone",
		"$4,321.09",
		"3:45 PM",
		"Dec 5, 2026",
		"Order #2026120512345678",
		"12.5 GB of 128 GB used",
	}},
	{"zh-Hans", []corpusFont{fontPingFangSC, fontHiraginoGB}, []string{
		"设置",
		"无线局域网",
		"蓝牙",
		"蜂窝网络",
		"个人热点",
		"通知",
		"声音与触感",
		"专注模式",
		"屏幕使用时间",
		"通用",
		"控制中心",
		"显示与亮度",
		"辅助功能",
		"隐私与安全性",
		"微信",
		"通讯录",
		"发现",
		"朋友圈",
		"扫一扫",
		"您的订单已发货，预计明天送达",
		"搜索联系人、群聊、聊天记录",
		"转账成功",
		"确认付款",
		"收款方",
		"立即还款",
		"查看更多评论",
		"今天天气晴，最高气温十八度",
		"已读",
	}},
	{"zh-Hant", []corpusFont{fontPingFangTC, fontPingFangHK}, []string{
		"設定",
		"無線區域網路",
		"藍牙",
		"行動服務",
		"個人熱點",
		"聲音與觸覺回饋",
		"螢幕使用時間",
		"一般",
		"控制中心",
		"螢幕顯示與亮度",
		"輔助使用",
		"隱私權與安全性",
		"您的訂單已出貨，預計明天送達",
		"搜尋聯絡人、群組、聊天記錄",
		"確認付款",
		"轉帳成功",
		"查看更多留言",
		"今天天氣晴朗，最高溫度十八度",
		"已讀",
		"錢包",
	}},
	{"ja", []corpusFont{fontHiraginoW3, fontHiraginoW6, fontMaru}, []string{
		"設定",
		"機内モード",
		"モバイル通信",
		"インターネット共有",
		"通知",
		"サウンドと触覚",
		"集中モード",
		"スクリーンタイム",
		"一般",
		"コントロールセンター",
		"画面表示と明るさ",
		"ホーム画面とアプリライブラリ",
		"アクセシビリティ",
		"壁紙",
		"プライバシーとセキュリティ",
		"ご注文の商品は明日お届け予定です",
		"ログインしてください",
		"キャンセル",
		"完了",
		"写真へのアクセスを許可しますか？",
		"ダウンロード中",
		"メッセージを入力",
		"既読",
		"おすすめ",
		"ひらがなとカタカナ",
		"今日の天気は晴れのち曇り",
		"送信しました",
		"友だちを追加",
		"すべて表示",
		"ポイントが貯まります",
	}},
	{"ko", []corpusFont{fontSDGothic, fontSDGothicB, fontMyungjo}, []string{
		"설정",
		"에어플레인 모드",
		"셀룰러",
		"개인용 핫스팟",
		"알림",
		"사운드 및 햅틱",
		"집중 모드",
		"스크린 타임",
		"일반",
		"제어 센터",
		"디스플레이 및 밝기",
		"홈 화면 및 앱 보관함",
		"손쉬운 사용",
		"배경화면",
		"개인정보 보호 및 보안",
		"주문하신 상품이 내일 도착할 예정입니다",
		"로그인해 주세요",
		"취소",
		"완료",
		"사진에 접근하도록 허용하겠습니까?",
		"다운로드 중",
		"메시지를 입력하세요",
		"읽음",
		"추천",
		"친구 추가",
		"모두 보기",
		"오늘 날씨는 맑음",
		"보냈습니다",
		"카카오톡",
	}},
	{"mix-zh", []corpusFont{fontPingFangSC, fontHiraginoGB}, []string{
		"余额宝 Balance 4,321.09 元",
		"¥128.00 已付款",
		"下午 3:45",
		"2026年12月5日 星期六",
		"iPhone 13 mini 的存储空间",
		"已下载 1.2 GB / 3.4 GB",
		"Apple ID 登录",
		"Wi-Fi 已连接",
		"订单号：2026120512345678",
		"15:30 发车 G1234 北京南站",
		"微信支付 WeChat Pay ¥58.50",
		"App Store 有 12 个更新",
		"最后更新：今天 09:41",
		"共 3 件商品，合计 ¥299.00",
		"Siri 与搜索",
		"打开 Safari 浏览器",
		"Download 下载完成 100%",
		"Hello 你好 Pinky",
	}},
	{"mix-ja", []corpusFont{fontHiraginoW3}, []string{
		"¥1,280（税込）",
		"午後3:45",
		"2026年12月5日(土)",
		"Apple IDでサインイン",
		"Wi-Fiに接続済み",
		"iPhoneストレージ 12.5 GB使用済み",
		"App Storeで入手",
		"Siriと検索",
		"残り3日",
		"注文番号：1234-5678",
	}},
	{"mix-ko", []corpusFont{fontSDGothic}, []string{
		"₩12,900",
		"오후 3:45",
		"2026년 12월 5일 (토)",
		"Apple ID로 로그인",
		"Wi-Fi 연결됨",
		"iPhone 저장 공간 12.5GB 사용 중",
		"App Store에서 받기",
		"주문 번호: 1234-5678",
	}},
}
