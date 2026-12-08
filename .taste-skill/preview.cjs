const http=require('http'),fs=require('fs'),path=require('path');
const root=path.resolve('internal/ui/dist');
http.createServer((req,res)=>{
 if(req.url.includes('/events')){res.writeHead(200,{'Content-Type':'text/event-stream'});return res.end(fs.readFileSync('.taste-skill/ready.sse'));}
 if(req.url.includes('/api/')){res.writeHead(200,{'Content-Type':'application/json'});return res.end('[]');}
 const target=path.resolve(root,'.'+decodeURI(req.url.split('?')[0]==='/'?'/index.html':req.url.split('?')[0]));
 if(!target.startsWith(root+path.sep)){res.writeHead(403);return res.end();}
 try{const mime={'.html':'text/html','.js':'text/javascript','.css':'text/css','.webp':'image/webp','.png':'image/png','.woff':'font/woff','.ttf':'font/ttf'};res.writeHead(200,{'Content-Type':mime[path.extname(target)]||'application/octet-stream'});res.end(fs.readFileSync(target));}catch{res.writeHead(404);res.end();}
}).listen(4188,'127.0.0.1',()=>console.log('preview ready 4188'));
