// Command stress renders random articles and validates link/anchor markers.
// Usage: go run ./internal/stress FILE.zim N
package main

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"zimreader/render"
	"zimreader/zim"
)

func main() {
	a, err := zim.Open(os.Args[1])
	if err != nil {
		panic(err)
	}
	n, _ := strconv.Atoi(os.Args[2])
	var total, worst time.Duration
	worstName := ""
	bad := 0
	for i := 0; i < n; i++ {
		e, err := a.RandomArticle()
		if err != nil {
			panic(err)
		}
		t := time.Now()
		src, err := e.Content()
		if err != nil {
			fmt.Println("content err", e.Path, err)
			continue
		}
		doc, err := render.Prepare(src, e.Path, render.Options{})
		if err != nil {
			fmt.Println("convert err", e.Path, err)
			continue
		}
		p, err := render.RenderPage(doc, 98, "dark", nil)
		if err != nil {
			fmt.Println("render err", e.Path, err)
			continue
		}
		d := time.Since(t)
		total += d
		if d > worst {
			worst, worstName = d, e.Path
		}
		missL, missA := 0, 0
		for _, lp := range p.LinkPos {
			if lp.Line < 0 {
				missL++
			}
		}
		for _, l := range p.AnchorLine {
			if l < 0 {
				missA++
			}
		}
		if missL > 0 || missA > 0 {
			bad++
			fmt.Printf("markers missing in %s: links %d/%d anchors %d/%d\n", e.Path, missL, len(p.LinkPos), missA, len(p.AnchorLine))
		}
	}
	fmt.Printf("%d articles, avg %v, worst %v (%s), bad %d\n", n, total/time.Duration(n), worst, worstName, bad)
}
