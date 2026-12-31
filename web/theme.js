// Run before the first paint, including when embedded under a proxy prefix.
(() => {
 const root=document.documentElement;
 const key='orbitops.theme:'+new URL('.',location.href).pathname;
 let saved;
 try{saved=localStorage.getItem(key)}catch{/* Storage may be unavailable in an iframe. */}
 root.dataset.theme=saved==='light'?'light':'dark';

 document.addEventListener('DOMContentLoaded',()=>{
  const toggle=document.querySelector('#themeToggle');
  const color=document.querySelector('meta[name="theme-color"]');
  function apply(light){
   root.dataset.theme=light?'light':'dark';
   toggle.setAttribute('aria-checked',String(light));
   color.content=getComputedStyle(root).getPropertyValue('--bg').trim();
  }
  apply(root.dataset.theme==='light');
  toggle.addEventListener('click',()=>{
   apply(root.dataset.theme!=='light');
   try{localStorage.setItem(key,root.dataset.theme)}catch{/* Keep the current page usable. */}
  });
  window.addEventListener('storage',event=>{
   if(event.key===key||event.key===null)apply(event.newValue==='light');
  });
 });
})();
