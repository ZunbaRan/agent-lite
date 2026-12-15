package shell

// ==================== Q-VERSION CHIBI FARM ANIMALS CATALOG ====================
//
// 10 adorable Q-version (chibi) Kynseed-style farm animals rendered via 3-view
// embedded pixel sprites (down / right / up, with west mirrored from right):
//   - Dogs (3 breeds): 柴犬 Shiba Inu, 柯基 Corgi, 萨摩耶 Samoyed
//   - Cats (3 breeds): 橘猫 Orange Tabby, 三花猫 Calico, 黑猫 Black Cat
//   - Livestock (3):   小猪 Pig, 小羊 Sheep, 小鸡 Chick
//   - Pond Bird (1):   小鸭子 Duck (swims strictly inside the Farm Duck Pond!)

type psAnimalDef struct {
	Kind     string
	Name     string
	Icon     string
	InPond   bool
	PetLines []string
}

var psAnimalCatalog = []psAnimalDef{
	{Kind: "dog_shiba", Name: "柴犬", Icon: "🐕", PetLines: []string{"汪汪！开心得把卷尾巴摇成小风扇～", "蹭蹭你的裤脚，眯起豆豆眼笑了！"}},
	{Kind: "dog_corgi", Name: "柯基", Icon: "🐶", PetLines: []string{"短腿哒哒哒原地转了两圈！", "大耳朵一抖一抖，歪头看着你～"}},
	{Kind: "dog_samoyed", Name: "萨摩耶", Icon: "🐩", PetLines: []string{"微笑天使扑过来蹭了一身软毛～", "像一团会跑的白云，吐着小舌头！"}},
	{Kind: "cat_orange", Name: "橘猫", Icon: "🐱", PetLines: []string{"喵呜～翻出白肚皮求摸摸！", "呼噜呼噜，圆滚滚地靠在你脚边～"}},
	{Kind: "cat_calico", Name: "三花猫", Icon: "🐱", PetLines: []string{"咪～优雅地舔了舔小爪子！", "尾巴尖轻轻勾了勾你的鞋带～"}},
	{Kind: "cat_black", Name: "黑猫", Icon: "🐈‍⬛", PetLines: []string{"金色大眼睛一眨一眨，发出了软软的喵！", "贴着你转了一圈，像小煤球一样可爱～"}},
	{Kind: "pig", Name: "小猪", Icon: "🐷", PetLines: []string{"哼哼～拱了拱草地，开心得直扭圆屁股！", "粉嫩嫩的小鼻子蹭了蹭你的手心～"}},
	{Kind: "sheep", Name: "小羊", Icon: "🐑", PetLines: []string{"咩咩～摸上去像刚晒过太阳的棉花糖！", "软绵绵地甩了甩毛茸茸的小耳朵～"}},
	{Kind: "chick", Name: "小鸡", Icon: "🐥", PetLines: []string{"叽叽喳喳！扑棱着圆圆的小黄翅膀～", "哒哒哒啄了一粒草籽，抬头冲你叫！"}},
	{Kind: "duck", Name: "小鸭子", Icon: "🦆", InPond: true, PetLines: []string{"嘎嘎～在水里扑腾出一圈清凉水花！", "小黄扁嘴点点水面，悠哉游哉滑过去～"}},
}

func psAnimalDefByKind(kind string) psAnimalDef {
	for _, d := range psAnimalCatalog {
		if d.Kind == kind {
			return d
		}
	}
	return psAnimalCatalog[0]
}
