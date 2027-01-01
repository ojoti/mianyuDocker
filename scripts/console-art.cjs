// Optional artwork rebuild: lucide-static@0.468.0 and @napi-rs/canvas@0.1.80.
// All runtime files are shipped in the control-plane binary.
const fs = require("node:fs");
const path = require("node:path");
const { createCanvas } = require("@napi-rs/canvas");
const out = path.resolve(__dirname, "../internal/api/web");
fs.mkdirSync(out, {recursive: true});
const icons = require("lucide-static/icon-nodes.json");
const selected = `activity arrow-left arrow-right arrow-up-right box boxes check chevron-down chevron-left chevron-right circle-alert circle-check circle-help circle-x
 clock cloud code-xml container copy cpu database download ellipsis eye eye-off file-text filter folder folder-kanban gauge globe hard-drive history hourglass
 key-round layers layout-grid link lock-keyhole log-out logs memory-stick menu network panel-left play plus refresh-cw rotate-ccw rotate-cw search server server-off
 settings-2 shield-check sliders-horizontal square square-terminal terminal timer trash-2 user webhook x zap`.trim().split(/\s+/);
const symbols = selected.map(id => {
  const contents = icons[id].map(([tag, props]) => {
    const attrs = Object.entries(props).map(([k, v]) => `${k}="${v}"`).join(" ");
    return `<${tag} ${attrs}/>`;
  });
  return `<symbol id="${id}" viewBox="0 0 24 24">${contents.join("")}</symbol>`;
});
fs.writeFileSync(path.join(out, "icons.svg"),`<svg xmlns="http://www.w3.org/2000/svg"><!-- lucide-static 0.468.0 ISC: see lucide.txt -->${symbols.join("\n")}</svg>`);
fs.copyFileSync(path.join(path.dirname(require.resolve("lucide-static/icon-nodes.json")), "LICENSE"), path.join(out, "lucide.txt"));

let c;
function draw(name, w, h, scale, fn) {
  const canvas = createCanvas(w * scale, h * scale);
  c = canvas.getContext("2d");
  c.scale(scale, scale);
  c.lineJoin = c.lineCap = "round";
  fn();
  fs.writeFileSync(path.join(out, name), canvas.toBuffer("image/png"));
}
function line(points, stroke, width = 1, fill) {
  c.beginPath();
  points.forEach(([x, y], i) => i ? c.lineTo(x,y) : c.moveTo(x,y));
  if (fill) {c.closePath();c.fillStyle=fill;c.fill()}
  if (stroke) {c.strokeStyle=stroke;c.lineWidth=width;c.stroke()}
}
function rect(x, y, w, h, color) {
  c.fillStyle = color;
  c.fillRect(x, y, w, h);
}
const azure = ["#659fff","#3576f6","#174ace"];
const ice = ["#f6fbff","#d9e9ff","#b9d5ff"];
const mist = ["#edf6ff","#c4deff","#94bcf6"];
function block(x,y,w,h,p,edge="#fff",weight=1) {
  const d=w*.535;
  line([[x-w,y],[x,y+d],[x,y+d+h],[x-w,y+h]],edge,weight,p[1]);
  line([[x,y+d],[x+w,y],[x+w,y+h],[x,y+d+h]],edge,weight,p[2]);
  line([[x-w,y],[x,y-d],[x+w,y],[x,y+d]],edge,weight,p[0]);
}
draw("mark.png",44,44,4,()=>{
  block(22,23,20,9,azure,"#fff",1.3);
  block(22,12,20,8,azure,"#fff",1.3);
  line([[13,12],[22,7.2],[31,12],[22,16.8]],null,0,"white");
});
function chassis(x,y,w,color=ice) {
  const h=w*.32;
  block(x,y,w,h,color,"#fff",1.3);
  for(let i=0;i<3;i++){
    const dx=w*(.74-i*.093);
    line([[x-dx,y+(w-dx)*.535+h*.43],[x-dx,y+(w-dx)*.535+h*.62]],color===azure?"#dcfbff":"#6699df",w*.043);
  }
  line([[x+w*.19,y+w*.81*.535+h*.5],[x+w*.79,y+w*.21*.535+h*.5]],color===azure?"#8df3db":"#86b4ed",w*.045);
}
function stack(x,y,w) {
  block(x,y+10,w*1.32,w*.11,ice,"#c6ddf8");
  chassis(x,y-3,w,mist);
  chassis(x,y-w*.41,w,azure);
  chassis(x,y-w*.78,w);
  for(const [i,j,p] of [[0,-.45,ice],[-.38,-.22,mist],[.38,-.22,azure],[0,0,ice]]){
    block(x+i*w,y-w*.96+j*w,w*.33,w*.32,p,"#fff",1.4);
  }
}
draw("empty.png",180,140,2,()=>{
  line([[2,87],[45,64],[129,109],[173,85]],"#aacbf8",1.2);
  stack(90,83,48);
  block(26,90,10,9,azure);
  block(149,61,11,10,mist);
});
draw("blueprint.png",1440,900,1.5,()=>{
  rect(0,0,1440,900,"#f4f8fd");
  for(let i=-40;i<45;i++){
    for(let j=-40;j<45;j++){
      const x=720+(i-j)*42,y=450+(i+j)*22.47;
      if (x< -90||x>1530||y< -80||y>980) continue;
      const alpha=Math.min(1,Math.max(.1,(Math.abs(x-720)-140)/480));
      line([[x-42,y+22.47],[x,y],[x+42,y+22.47]],`rgba(137,174,215,${.23*alpha})`,.8);
      if((i+j)%3===0) {
        rect(x-2,y-.5,4,1,`rgba(92,143,209,${alpha*.56})`);
        rect(x-.5,y-2,1,4,`rgba(92,143,209,${alpha*.56})`);
      }
    }
  }
  function traces(x,y,direction) {
    c.save();
    c.translate(x,y);
    c.scale(direction,1);
    for(const [coords,color] of [
      [[[0,0],[165,-88],[238,-49],[355,-112]],"#79adfa"],
      [[[-356,-57],[-219,16],[-149,-21],[0,58],[164,-30],[232,6]],"#639ff4"],
      [[[-275,206],[-85,104],[11,155],[128,92],[128,34],[302,-59]],"#b3ceed"],
      [[[-300,-150],[-128,-58],[-128,-28],[9,45],[184,-48]],"#7acdc9"],
      [[[-180,239],[-35,161],[-105,124],[-105,84],[-18,38]],"#9cbde9"],
      [[[12,85],[96,40],[168,79],[228,47]],"#73a5ed"]
    ]){
      line(coords,color,1.35);
      for (const pt of [coords[0],coords.at(-1)])block(pt[0],pt[1],5,2,["#fff",color,color],color);
    }
    block(-192,-137,55,12,ice,"#c3dcf9");
    block(-192,-156,27,25,mist);
    block(170,-129,50,12,ice,"#bfd6f6");
    block(170,-161,30,29,azure);
    stack(0,0,93);
    block(201,67,40,8,ice,"#c4dcf8");
    block(201,42,22,22,["#92e4d7","#51c5b8","#28ab9f"]);
    block(-148,94,23,24,azure);
    block(-101,119,19,20,mist);
    c.restore();
  }
  traces(196,635,1);
  traces(1252,325,-1);
});
