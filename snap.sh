go build -o minici ./cmd/minici
cd examples/shop
../../minici run
cp prices.csv good.csv; echo 'bread,sixty' >> prices.csv
../../minici run || true
mv good.csv prices.csv
../../minici serve & sleep 1
shot() { google-chrome --headless --hide-scrollbars --window-size=1000,$3 --screenshot="$PWD/../../shots/$1.png" "http://127.0.0.1:8090$2" 2>/dev/null; }
shot runs / 260
shot run /runs/2 420
shot log /runs/2/002.log 330
