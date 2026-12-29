'use strict';

let activeUpload=null;
function cancelUploads(){
 if(activeUpload){
  activeUpload.stop=true;
  activeUpload.request?.abort();
 }
}

function fileSize(bytes){
 if(bytes<1024)return bytes+' B';
 const unit=bytes<1048576?1024:1048576;
 return +(bytes/unit).toFixed(1)+(unit===1024?' KiB':' MiB');
}

function uploadRequest(batch,path,body,progress){
 return new Promise((resolve,reject)=>{
  const req=new XMLHttpRequest();
  batch.request=req;
  req.open('POST',new URL(path,apiBase));
  req.setRequestHeader('Authorization','Bearer '+batch.session);
  req.setRequestHeader('Accept','application/json');
  if(body instanceof Blob)req.setRequestHeader('Content-Type','application/octet-stream');
  else if(!(body instanceof FormData)){
   req.setRequestHeader('Content-Type','application/json');
   body=JSON.stringify(body);
  }
  req.timeout=630000;
  if(progress)req.upload.onprogress=e=>{if(e.lengthComputable)progress(e.loaded/e.total)};
  const transient=message=>reject(Object.assign(new Error(message),{retryable:true}));
  req.onerror=()=>transient('上传连接中断，请检查网络和代理。');
  req.ontimeout=()=>transient('上传超时，请先核对操作记录。');
  req.onabort=()=>reject(new Error('已取消上传'));
  req.onload=()=>{
   let data;
   try{data=JSON.parse(req.responseText)}catch{}
   if(req.status===401){
    batch.expired=true;
    reject(new Error('会话已过期，请重新登录。'));
   }else if(req.status===413){
    reject(new Error(data?.error||'代理拒绝了文件大小，请检查上传限制。'));
   }else if([502,503,504].includes(req.status)){
    transient('代理返回 HTTP '+req.status+'，请核对操作记录和目标目录后重试。');
   }else if(req.status!==200){
    reject(new Error(data?.error||'上传失败（HTTP '+req.status+'），请检查代理和服务器。'));
   }else resolve(data);
  };
  req.send(body);
 });
}

async function sendFile(batch,file,dir,onProgress){
 const chunkBytes=state.upload.chunkBytes;
 let result;
 if(file.size<=chunkBytes||!chunkBytes){
  const form=new FormData();
  form.append('directory',dir);
  form.append('file',file);
  result=await uploadRequest(batch,'upload',form,fraction=>onProgress(Math.floor(fraction*100)));
 }else{
  const id=uid();
  let offset=0,started=false;
  // Retry only operations that can safely replay a lost acknowledgement.
  async function sendPart(path,body,progress){
   for(let attempt=0;;attempt++){
    if(batch.stop)throw new Error('已取消上传');
    try{return await uploadRequest(batch,'upload/'+path,body,progress)}
    catch(err){
     if(!err.retryable||attempt>=2||batch.stop)throw err;
     onProgress(Math.floor(offset*100/file.size),'重试 '+(attempt+1)+'/2');
     await new Promise(resolve=>setTimeout(resolve,500*(attempt+1)));
    }
   }
  }
  try{
   const first=await sendPart('start',{id,name:file.name,directory:dir,size:file.size});
   if(first?.offset!==0)throw new Error('上传初始化失败，请检查代理返回的数据。');
   started=true;
   while(offset<file.size){
    const end=Math.min(file.size,offset+chunkBytes);
    const ack=await sendPart('chunk?id='+id+'&offset='+offset,file.slice(offset,end),fraction=>{
     onProgress(Math.floor((offset+fraction*(end-offset))*100/file.size));
    });
    if(ack?.offset!==end)throw new Error('服务器确认的文件位置不一致，请重试。');
    offset=end;
    onProgress(Math.floor(offset*100/file.size));
   }
   result=await sendPart('finish',{id});
  }catch(err){
   if(!batch.expired&&(started||batch.stop||err.retryable)){
    fetch(new URL('upload/cancel',apiBase),{method:'POST',mode:'same-origin',redirect:'error',keepalive:true,
     headers:{'Content-Type':'application/json','Authorization':'Bearer '+batch.session},body:JSON.stringify({id})}).catch(()=>{});
   }
   throw err;
  }
 }
 if(typeof result?.path!=='string'||result.size!==file.size)throw new Error('服务器未返回有效的文件信息，请核对操作记录。');
 return result;
}

function openUpload(initial=[]){
 const settings=state.upload;
 const view=openModal('文件上传','upload',`
  <section class="transfer">
   <div class="bar"><strong>${icon('server',16)}${esc(state.host.name)}</strong>
    <small>${state.demo?'模拟环境 · 文件保存在模拟目录':'上传后不会自动执行'}</small></div>
   <button type="button" id="dropZone">
    ${icon('upload',26)}
    <span><b>选择文件</b> 或将文件拖到此处</span>
    <small>可多选，每个文件最大 ${fileSize(settings.maxBytes)}，同名文件不覆盖</small>
   </button>
   <input id="uploadFiles" type="file" multiple hidden>
   <label for="uploadDir">保存位置</label>
   <div class="uploadPath"><code>${esc(settings.directory)}/</code>
    <input id="uploadDir" placeholder="子目录（可选）" autocomplete="off" spellcheck="false" maxlength="1024"></div>
   <small>支持多级子目录，如 releases/v1，缺少的目录会自动创建。</small>
   <div id="uploadQueue"></div>
   <div id="uploadStatus" role="status" hidden></div>
   <div class="actions">
    <span class="muted" id="uploadTotal">未选择文件</span>
    <button type="button" class="btn" id="uploadCancel">取消</button>
    <button type="button" class="btn primary" id="uploadStart" disabled>开始上传</button>
   </div>
  </section>`);
 const pick=$('#uploadFiles'),dir=$('#uploadDir'),zone=$('#dropZone'),queue=$('#uploadQueue');
 const start=$('#uploadStart'),cancel=$('#uploadCancel'),status=$('#uploadStatus');
 const entries=[];
 let running=false;
 function renderQueue(){
  queue.innerHTML=entries.map((item,i)=>`
   <div class="uploadRow">
    <span class="fileIcon">${icon(item.path?'ok':'file',18)}</span>
    <div class="fileInfo">
     <b>${esc(item.file.name)}</b>
     <small>${fileSize(item.file.size)}${item.path?' · 已保存':''}</small>
     ${item.path?'<code>'+esc(item.path)+'</code>':''}
     ${item.message?'<div class="fileNotice">'+esc(item.message)+'</div>':''}
     ${item.sending?'<progress max="100" value="0" aria-label="上传进度"></progress>':''}
    </div>
    ${item.sending?'<small class="percent">0%</small>':item.path?
     `<button class="icon" title="复制路径" aria-label="复制路径" data-path="${i}">${icon('copy',16)}</button>`:
     `<button class="icon" title="移除" aria-label="移除" data-remove="${i}" ${running?'disabled':''}>${icon('close',16)}</button>`}
   </div>`).join('');
  const total=entries.reduce((n,item)=>n+item.file.size,0);
  $('#uploadTotal').textContent=entries.length?entries.length+' 个文件 · '+fileSize(total):'未选择文件';
  const complete=entries.length>0&&entries.every(item=>item.path);
  start.hidden=complete;
  start.disabled=running||!entries.some(item=>!item.path&&!item.tooBig);
  start.textContent=running?'上传中…':entries.some(item=>item.message&&!item.path&&!item.tooBig)?'重试上传':'开始上传';
  cancel.classList.toggle('primary',complete);
  cancel.textContent=running?'取消上传':entries.some(item=>item.path)?'完成':'取消';
  dir.disabled=zone.disabled=pick.disabled=running;
 }
 function add(files){
  if(running)return;
  for(const file of files){
   const tooBig=file.size>settings.maxBytes;
   entries.push({file,tooBig,message:tooBig?'超出 '+fileSize(settings.maxBytes)+' 限制，请移除此文件。':''});
  }
  pick.value='';status.hidden=true;renderQueue();
 }
 zone.onclick=()=>pick.click();
 pick.onchange=()=>add(pick.files);
 zone.ondragover=e=>{e.preventDefault();zone.classList.add('dragging')};
 zone.ondragleave=()=>zone.classList.remove('dragging');
 zone.ondrop=e=>{e.preventDefault();zone.classList.remove('dragging');add(e.dataTransfer.files)};
 queue.onclick=async e=>{
  const button=e.target.closest('button');
  if(!button)return;
  if('remove' in button.dataset){
   entries.splice(+button.dataset.remove,1);status.hidden=true;renderQueue();return;
  }
  const text=entries[+button.dataset.path].path;
  try{await navigator.clipboard.writeText(text);button.title='已复制';button.innerHTML=icon('ok',16)}
  catch{
   const range=document.createRange();
   range.selectNodeContents(button.closest('.uploadRow').querySelector('code'));
   const sel=window.getSelection();
   sel.removeAllRanges();sel.addRange(range);
   if(document.execCommand('copy')){button.title='已复制';button.innerHTML=icon('ok',16)}
   else inlineMessage(status,'已选中文件路径，请手动复制。',true);
  }
 };
 cancel.onclick=()=>running?cancelUploads():closeModal();
 start.onclick=async()=>{
  if(running||activeUpload)return;
  const directory=dir.value.trim();
  const pending=entries.filter(item=>!item.path&&!item.tooBig);
  const batch={stop:false,session};
  activeUpload=batch;running=true;status.hidden=true;
  try{
   for(const item of pending){
    if(batch.stop||batch.expired)break;
    item.sending=true;item.message='';
    renderQueue();
    const progress=queue.querySelector('progress'),percent=queue.querySelector('.percent');
    progress.closest('.uploadRow').scrollIntoView({block:'nearest'});
    try{
     const result=await sendFile(batch,item.file,directory,(value,label)=>{
      progress.value=value;
      percent.textContent=label||(value===100?'保存中':value+'%');
     });
     item.path=result.path;item.message=result.warning;
    }catch(err){item.message=err.message}
    finally{item.sending=false;batch.request=null}
   }
  }finally{running=false;activeUpload=null}
  if(view!==lastView)return;
  if(batch.expired){closeModal();clearSession();login(openUpload);return}
  renderQueue();
  const count=entries.filter(item=>item.path).length;
  if(batch.stop)inlineMessage(status,'上传已取消，已保存的文件将保留。');
  else if(entries.some(item=>item.path&&item.message))inlineMessage(status,'已保存 '+count+' 个文件，部分操作记录写入失败。请查看文件提示。');
  else if(count===entries.length)inlineMessage(status,'上传成功，共保存 '+count+' 个文件。',true);
  else inlineMessage(status,`已保存 ${count} 个文件，另有 ${entries.length-count} 个未上传。`);
 };
 if(initial.length)add(initial);
}

function bindUploadDrop(){
 const composer=$('#composer');
 composer.addEventListener('dragover',e=>{
  if(!e.dataTransfer.types.includes('Files'))return;
  e.preventDefault();composer.classList.add('dragging');
 });
 composer.addEventListener('dragleave',()=>composer.classList.remove('dragging'));
 composer.addEventListener('drop',e=>{
  composer.classList.remove('dragging');
  const files=Array.from(e.dataTransfer.files);
  if(!files.length)return;
  e.preventDefault();
  authorized(()=>openUpload(files));
 });
}
