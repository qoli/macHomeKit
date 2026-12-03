package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"time"

	"fyne.io/systray"
)

func main() { systray.Run(ready, func() {}) }
func ready() {
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	black := color.RGBA{0, 0, 0, 255}
	for y := 5; y < 28; y++ {
		for x := 6; x < 27; x++ {
			if x < 10 || x > 22 || (y > 14 && y < 18) {
				img.Set(x, y, black)
			}
		}
	}
	var icon bytes.Buffer
	png.Encode(&icon, img)
	systray.SetTemplateIcon(icon.Bytes(), icon.Bytes())
	systray.SetTooltip("macHomeKit")
	state := systray.AddMenuItem("正在讀取服務狀態…", "")
	state.Disable()
	systray.AddSeparator()
	open := systray.AddMenuItem("開啟設定頁面", "")
	start := systray.AddMenuItem("啟動服務", "")
	stop := systray.AddMenuItem("停止服務", "")
	systray.AddSeparator()
	quit := systray.AddMenuItem("退出選單", "")
	label := "gui/" + strconv.Itoa(os.Getuid()) + "/cc.ronniewong.macHomeKit"
	update := func() {
		r, e := http.Get("http://127.0.0.1:18124/api/status")
		if e != nil {
			state.SetTitle("服務已停止")
			return
		}
		defer r.Body.Close()
		var v struct {
			Runtime struct {
				Event string `json:"event"`
			}
		}
		if e = json.NewDecoder(r.Body).Decode(&v); e != nil {
			state.SetTitle("無法讀取狀態")
			return
		}
		state.SetTitle("整合引擎：" + v.Runtime.Event)
	}
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		update()
		for {
			select {
			case <-open.ClickedCh:
				exec.Command("open", "http://127.0.0.1:18124").Start()
			case <-start.ClickedCh:
				if e := exec.Command("launchctl", "kickstart", label).Run(); e != nil {
					state.SetTitle("服務啟動失敗")
				} else {
					update()
				}
			case <-stop.ClickedCh:
				if e := exec.Command("launchctl", "kill", "SIGTERM", label).Run(); e != nil {
					state.SetTitle("服務停止失敗")
				} else {
					update()
				}
			case <-quit.ClickedCh:
				systray.Quit()
				return
			case <-ticker.C:
				update()
			}
		}
	}()
}
